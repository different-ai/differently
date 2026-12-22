# Changelog

All notable changes are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased] — on `pre-release`

### Added

- **`differently up` for code you do not trust, on your own machine.** With
  `--where here --code untrusted` it makes the Docker host stack
  [under gVisor](docs/deploy/docker.md#with-one-command), with the network
  block, and creates a first sandbox that must have `isolation.gvisor`. It
  refuses where Docker has no `runsc` or the server image is too old, says
  why a start failed, and never switches a setup between plain containers
  and gVisor.

## [0.1.0-rc.13] — release candidate

### Added

- **The SDKs are ready for npm and PyPI.** Each release now builds
  `@differently/sdk` and `differently-sdk`, installs both into empty projects,
  runs a sandbox with them and attaches them to the GitHub release. Neither
  is on its registry yet: publishing starts when the owner has set the
  registries up ([publishing the SDKs](docs/maintaining.md#publishing-the-sdks)).
  Until then, install them from the repository as before.
- **`differently up`: a real server and a first sandbox with one command.**
  It asks whether the code may run at a provider and whether you trust it,
  shows what it will create and what costs money, and then starts one server
  that keeps its records and runs a command in a sandbox. At a provider
  (Freestyle or Daytona) the setup is one background process, with the
  provider's key read from the environment or a file and never copied. On
  your own machine it is the Docker host stack, for code you trust. Code you
  do not trust is never put in a plain container. `up` again resumes,
  `up status` reports, and `up stop` keeps the records unless you add
  `--delete-data`. Scripts use flags and `--json`
  ([guide](docs/deploy/one-server.md#with-one-command)).
- **Code you do not trust, on one Docker host without KVM.** With
  `COMPOSE_PROFILES=gvisor`, the
  [Compose file](docs/deploy/docker.md#for-code-you-do-not-trust-gvisor) runs
  every sandbox under gVisor and blocks it from the other sandboxes, the
  host, private networks and cloud metadata, with nftables rules on the host.
  The internet is blocked too, until `SANDBOX_INTERNET_DNS` allows it. The
  stack refuses to start if gVisor or the block is missing. CI runs it and
  probes from inside a sandbox. OpenSandbox pools take `isolation: gvisor`,
  offered as `isolation.gvisor` and never as a microVM; such a pool has no
  egress rules by host name, and no snapshots or fork by default. The default
  stack is unchanged: plain containers, which this work confirmed can run
  commands in each other.
- **Pick what you need.** [One page](docs/guides/pick-what-you-need.md) says
  what the smallest setup is for each need, what to add when a new need
  appears, what each piece requires and what you can do without, with three
  examples and the questions an agent should ask.
- **One server and a provider account.** [A guide](docs/deploy/one-server.md)
  for the smallest setup that isolates sandboxes: one `differently-server`
  process and a Freestyle or Daytona account, with no database, no
  Kubernetes and no runtime of your own.

### Changed

- **The SDKs carry the release's version.** Both said `0.1.0` in every
  candidate. They now name the release, `0.1.0-rc.13` or in Python's form
  `0.1.0rc13`, in the package and in the `User-Agent` they send.
- **The website's first page is about sandboxes.** It has seven sections in
  place of thirteen. A picker takes where your code may run and what else you
  need, and shows the smallest setup, what it takes and what you can leave
  out.
- **The README and `differently --help` start with sandboxes.** The README
  goes from the first command to the smallest setup for each need, and its
  test history moved to the
  [readiness record](docs/release/v0.1.0-readiness.md). `differently --help`
  lists the sandbox commands and keys first.
- **Agents recommend the smallest setup.** The agents guide (`/agents.txt`),
  the skill and `/llms.txt` start with what the person needs, name the
  smallest setup that fits and what they do not need, and say when
  Differently is not needed yet. Deploying applications has its own guide,
  [served as `/agents-applications.txt`](docs/guides/agents-applications.md).
- **The plan for v0.1.0.** [docs/release/stable-plan.md](docs/release/stable-plan.md)
  sets the direction for the first stable release: lead with sandboxes,
  design and build for sandboxes and application stacks together, and run
  every row of its matrix on AWS, Google Cloud and Azure, with OpenWork on
  Differently, before the tag. `AGENTS.md` names it as the current priority.
- **The pages say what one server needs: no database.** The deployment
  overview, the architecture page, the features page, `llms.txt`, the
  organization guide and the AWS, Google Cloud and Azure guides said or
  implied that Differently needs PostgreSQL. One server keeps its records in
  files or SQLite, and PostgreSQL is for several replicas. The three cloud
  guides now install one server first and give the replicas as a second
  values file. `make first-contact` keeps it that way.
- **The first three commands stay in the terminal.** The README, the home
  page, the quickstart, the agents guide and the skill now give the install
  command, `differently run -- echo hello` and `differently-server --dev`.
  The third was `differently console`. The quickstart keeps the console as
  its own section, for when you want a window.

### Fixed

- **The deployment pages agree on sandbox egress.** A pool's `egress` setting
  is sent to OpenSandbox with every sandbox; four pages said Differently did
  not configure it. The air-gapped values set it, and set three replicas.
- **Stored provider keys do not need Postgres.** The keys guide said they
  did; files and SQLite keep them too.

## [0.1.0-rc.12] — release candidate

### Added

- **Stop and start, snapshots and fork on a GKE cluster `cloud apply`
  creates.** With `runtime.opensandbox` on a Google Cloud target,
  `differently cloud apply` creates an Artifact Registry repository for
  sandbox disks, lets nodes read it, and installs a job that keeps a
  one-hour push sign-in fresh through Workload Identity, with no service
  account key. A pool on that cluster offers `lifecycle.stop-start`,
  `snapshots.disk` and `fork`. Run on GKE on 2026-12-10; AWS and Azure
  targets get no registry yet
  ([the snapshot registry](docs/guides/infrastructure-file.md#the-snapshot-registry-on-google-cloud)).

- **A page for choosing where sandboxes run.**
  [Choose where sandboxes run](docs/guides/sandbox-choices.md) says which
  features each choice gives (a cluster from `differently cloud apply`, the
  same with a snapshot registry and the ingress gateway, Fast Sandbox, one
  Docker host, Freestyle, Daytona), what turns the rest on, where each cloud
  stops and what has run. The agents guide and the skill tell an agent to
  ask what the sandboxes need and to say what an option does not give.

### Changed

- **CI is a quick run, and the slow checks run apart from it.** A pull
  request, a release prep pull request, the `pre-release` into `main` pull
  request and a release tag wait only for `ci.yml`: format, vet, the Go
  tests without the race detector on five runners, the chart and Compose
  lints, the stack people install started once, the console and the SDKs.
  The race detector, Postgres, the end-to-end suite, the kind clusters, the
  published image and the image builds are `deep.yml`: `make deep` starts
  it for a branch or a tag, and it runs each night on `pre-release` and
  after a push to `main`. Its result is the `deep checks` status on the
  commit, and a failed nightly run opens an issue. A release prep pull
  request that only renames the release waits for half a minute, and
  `release.yml` runs its checks and its four builds side by side
  ([what CI runs](docs/maintaining.md#what-ci-runs)).
- **The CLI no longer sends you to the console.** A command that finds no
  server on this machine now says to start `differently-server --dev` in
  another terminal. It used to say to run `differently console`, which
  opens a window. `differently doctor -o json` gives the same command as
  its next step. `differently --help` starts with commands that stay in
  the terminal, `differently discover` suggests
  `differently run -- echo hello`, and the install script ends with
  `differently run` and `differently-server --dev`. `differently console`
  works as before, for you or for an agent that shows you a screen.

## [0.1.0-rc.11] — release candidate

### Added

- **An agent shows you a screen in the console.**
  `differently console show SCREEN [PROJECT] [--highlight WORDS]` moves the
  running console's window to a screen, brings it to the front on macOS,
  and outlines the first thing on the screen whose words match. A project is
  named by its name or ID; any console address works too. With `-o json` the
  answer says where the window is, whether it answered and what it
  outlined, with `ok`, `reasons` and `next`. With no window open, the
  console opens one at the screen. The agents guide, the agent skill and
  `llms.txt` now tell agents to work in the CLI and show the person in the
  console, mapping questions ("what is connected?", "what is deployed?",
  "where do I change this?") to screens, and never to open the console in a
  browser of their own.

- **The sandbox runtime on any cluster, with one command.**
  `differently cloud opensandbox --context CONTEXT` installs OpenSandbox
  1.2.0's Kubernetes runtime on a cluster named by its kubectl context, the
  same install `differently cloud apply` runs with `runtime.opensandbox`:
  one you created yourself, an EKS cluster the install wizard does not
  serve, or a local one. Without `--yes` it lists the steps and exits 3.
  `--key-namespace NAMESPACE` copies the runtime's API key into the
  namespace Differently's chart is installed in, without printing it, so
  the chart needs only `opensandbox.existingSecret=opensandbox-api-key`.
  A new check, `make opensandbox-cluster-check`, runs the whole path on a
  kind cluster and in CI: the runtime, the chart and server image from the
  checkout, a healthy pool, a sandbox whose output comes back byte for
  byte, a pool with `egress: none` that opens no connection out, and a pod
  with a key for one project that starts a sandbox and is refused on an
  admin route. Nothing here has run on EKS or AKS.

### Changed

- **The console window is a temporary app.** `differently console` starts
  the window's browser with a profile folder made for that run, so it runs
  apart from your own browser, with none of your tabs, extensions or
  sign-ins. Ctrl-C closes the window and deletes the folder.
- **One console per machine.** A running console records itself in
  `~/.differently/console.json` (readable by you alone), and a second
  `differently console` brings its window forward instead of starting
  another. When port 7878 is taken and no `--port` is given, the console
  picks a free port.
- **No token in the output while a window is open.** `differently console`
  prints the window's address without a token; the session link is printed
  only with `--no-open` or when no window could open. The control token in
  the record opens the console's control routes and nothing else.

### Fixed

- **The install command installs the newest release again.** `install.sh`
  took the first release GitHub listed. GitHub lists the releases of one day
  by name, so from the day `v0.1.0-rc.10` was published the command installed
  `v0.1.0-rc.9`, which has no `differently wait`, `remove` or `cloud destroy`.
  The script now takes the highest version in the list. Numbers compare as
  numbers, and a release is above its own candidates. The releases feed,
  which the script reads when the list does not answer, is ordered the same
  way.
- **A Key Vault address is written as one string literal.** On Container
  Apps, each secret an app reads is a reference to
  `<vault address>secrets/NAME/VERSION`, and the version is what `az`
  answered. The rendered Terraform put that text between quotes of its own,
  so a quote or a template sequence in it would have ended the string. It is
  now `join("", [azurerm_key_vault.stack.vault_uri, "secrets/NAME/VERSION"])`,
  with the literal written by the function that escapes every other value.
  The address it evaluates to is the same.
- **A private pool from the install wizard returns output as it is.** The
  wizard's pool on OpenSandbox's Kubernetes runtime now sets
  `lineEndings: kept`, which the `execd` its **Install OpenSandbox** step
  installs (release 1.2.0) needs. Without it, output that ended without a
  newline came back with one added (`printf ok` gave `ok\n`); seen on a
  kind cluster.
- **A new EKS cluster has a default StorageClass.** The EKS configuration
  `differently cloud apply` renders turns on the EBS CSI add-on's own
  StorageClass (`ebs-csi-default-sc`) as the cluster's default. A new EKS
  cluster marks no class as the default, so a claim that names none, which
  is what Differently's chart and a stack's database in a container write,
  would never bind. The rendered files pass `validate`; they have not been
  applied to an AWS account.
- **The refusal of a `sandboxes` need on an installation with no pool** no
  longer says `differently cloud apply` registers the pool: it installs
  OpenSandbox, and the installation's chart registers it.

## [0.1.0-rc.10] — release candidate

### Added

- **What each command needs.** A new page, `docs/guides/permissions.md`,
  says what each command reads and changes on a cluster and on each cloud,
  and the smallest built-in role for it. On a cluster that is `edit` in
  the stack's namespace for `diff`, `apply`, `update` and `status`. `view`
  is not enough, because it excludes the Secrets Helm keeps releases in.
  The in-cluster updater and the ingress need `cluster-admin` once. The page
  also shows what you are told when the cluster refuses, and marks what has
  not been run with a narrow account. The agents guide and the agent skill
  link it. `docs/stacks/verification.md` records the run on kind of
  December 9, 2026: version ranges, the window, downtime, feed problems, a
  failed update, and people with `edit`, `admin` and `view` in one
  namespace.
- **A trial address, with no DNS.** A stack on a cluster may say
  `inputs.address: trial`. `diff` and `apply` read the address of the
  cluster's ingress controller and name the stack
  `<stack>.<address>.sslip.io`, each address's subdomain in front, with
  its certificate from the ClusterIssuer `differently`. An AWS load
  balancer's host name is resolved to its lowest IPv4 address. It is
  opt-in and for trials only: `diff` says sslip.io is a public DNS service
  run by a third party. A cluster with no controller of Differently's, one
  whose load balancer has no address yet, a local cluster on node ports, a
  stack with its own ingress class, `profile: production` or the updater in
  the cluster, and ECS, Cloud Run and Container Apps are refused, with the
  reason. A context that may not read the controller's Service is told the
  one permission the trial takes, `get` on Service `traefik` in namespace
  `differently-ingress`. `remove` reads no trial address, so a trial stack
  comes down after its controller is gone
  ([a trial address](docs/stacks/deploy.md#a-trial-address-with-no-dns)).
  In both GKE runs, on 2026-12-04 and 2026-12-09, the person looked up the
  load balancer's IP, typed sslip.io names into the setup file and applied
  again.
- **`apply` says what to do next.** Once it deploys a stack, `apply` lists
  its addresses, each tried once over HTTPS with the first that answers
  marked, and the chart's first-run steps. An address with a certificate
  from a self-signed issuer is marked too, with the browser's warning
  said; one whose certificate is not there yet gives the `kubectl … get
  certificate` that shows why, and a 5xx is not ready. `differently status
  -o json` gives the same in each stack's `open` field, from the hosts the
  release's Ingresses answer on, with what differs from the setup file. A chart's description can
  name the steps under the new optional `firstRun`: a line of text, and an
  address to open or a Secret key to read
  ([first-run steps](docs/stacks/chart-contract.md#first-run-steps)). A
  key comes with the person's own command that reads it where the stack
  runs (`kubectl`, `aws secretsmanager`, `gcloud secrets` or
  `az keyvault`); Differently never reads or prints the value. OpenWork's
  description names administrator setup and its one-time bootstrap code,
  which the person on GKE had to find with `kubectl` and `base64` by hand.
- **`cloud apply` waits for the load balancer's address.** Installing
  the ingress on a cloud now waits, at most five minutes and saying so
  every 30 seconds, for the cloud to give the controller's load balancer
  its address, and names it: its IPv4 address when it has one of each. Having none by then is not a failure: the next
  diff shows it ([the infrastructure file](docs/guides/infrastructure-file.md)).
  The first apply on GKE on 2026-12-09 ran 13.6 minutes and ended with
  "the load balancer has no address yet; run diff again in a minute".

- **Every update report says why a newer version waits, and what to do.**
  `differently update`, `--check`, `--due` (and the updater's job log),
  `differently status` and the console's Updates section give each newer
  version that waits for a person its reason and the steps and command
  that move it on, in the same words, from the stack's update record.
  `status` now reads that record on a cluster too. `differently update -o
  json` and `differently status -o json` give the same under `waiting`
  (`reason`, `why`, `do`, `command`), so an agent can act on it.
  - A version whose `stack.yaml` changed the settings the stack gives says
    what it dropped, what it asks for now and the setup file's change, read
    by comparing the installed version's description with the new one.
    OpenWork 0.18.79 traded its mail part's `mailHost`, `mailPort`,
    `mailUser`, `mailSecure` and `SMTP_PASS` for one key, `EMAIL_URL`, and
    the updater said only "the chart asks for no such input".
  - A version that needs downtime says "0.18.79 is ready and needs your OK
    because it stops the application for its migration (rolling: false)",
    with `differently update --accept-downtime openwork`.
  - `differently update --accept-downtime --in-window STACK` accepts that
    downtime ahead of time: nothing changes now, and the updater takes that
    version inside the window only while the version, its chart's sha256
    in the signed feed and every reason still match. Anything else waits
    for a person again: the updater withdraws an acceptance that no longer
    matches and says what changed, and `status` and the console never say
    it is taken. The acceptance is written spent before the update that
    uses it starts.
  - `differently update` takes the stack's name as an argument, as
    `status` does; `--stack` still works.
  - When the installed version refuses an entry written for a newer one,
    `diff` and `apply` say that `differently update STACK` crosses to it.
  - `status` and a person's `update` say when the updater in the cluster
    reads an older copy of the setup file than the file, and that `apply`
    refreshes it: apply records a digest of the copy on the updater.
  - An update says that the chart's sha256 matched the signed feed.
  - A refused feed says why and what to do: a key the stack does not trust
    (the author may have rotated), a signature that no longer matches, an
    older copy, an expired feed. A tampered chart and a chart that fails
    the contract name the author as the one to tell, and list each item.
    A range that leaves out the installed version, and an installed version
    taken out of the feed, are named.
  - `update -o json` gives `ok`, `reasons` and `next` on each element.
  - `diff` no longer offers a version an update failed on as what
    `differently update` takes: it says the version is held and that
    `--retry` tries it again. The console says a window that is open now,
    and until when, instead of when it next opens.
  Found on GKE on 2026-12-09, and in a kind run of each update pattern
  ([updates](docs/stacks/updates.md#when-an-update-waits-for-you)).
- **A trial comes down in two reviewed steps.** `differently remove STACK`
  takes a stack away: a snapshot of each managed database whose cloud
  keeps one past the database (on Cloud SQL after setting the instance to
  keep its backups; on Azure, which deletes a server's backups with it,
  none is taken and the plan says the data is lost), then the updater,
  the Helm release or the container-service deployment, the needs it runs
  as containers, its managed needs with the stack identity, and last the
  stack's Secrets. `differently cloud destroy TARGET` first turns off
  Terraform's deletion protection on a GKE cluster in the state, then
  destroys what the target's stacks shared; deletes the cluster's
  namespaces with LoadBalancer Services or volume claims, with each
  volume set to `Delete`, so the cloud removes the load balancers and
  disks before the cluster goes; destroys the cluster and network in the
  target's state; takes the target's kubectl context out of the
  kubeconfig; and deletes the state bucket unless `--keep-state-bucket`
  is given. A reviewed run prints its steps and what each took away (a
  namespace and its load balancer, a volume and its disk), and the
  tool's own output only for a step that fails or with `--verbose`. Like `cloud dns apply`, each prints what it deletes, what data
  is lost and what it keeps, with a review value that covers each
  resource by its address, and runs only that plan with `--review VALUE`;
  `-o json` prints the same. Both check that the target's kubectl context
  points at the cluster the cloud describes before they touch it. `remove`
  says what it read (the deployment, the namespace, the needs and updater
  states with their resources) and, on a cluster, pulls the chart only
  when something is left, at the version that is installed; it
  refuses while the state says a need has deletion protection on, and
  says how to lift it; it keeps Cloud SQL's final backup (30 days) unless
  `--no-final-backup` turns it off first, and names the final snapshot RDS
  keeps; it deletes Cloud Run secrets older charts left; it never deletes
  an `existing:` need and names each DNS entry that still points at the
  stack. `cloud destroy` refuses while a stack is deployed on the target
  (one only in the setup file does not stop it),
  while the cluster cannot be read, and, when the plan is printed, a file
  that differs from the state so that turning off the protection would
  change more. When the cloud says a resource in the state is gone, or the
  tool could not save a state, the error gives the `state rm`,
  `force-unlock` and `state push` commands filled in. Neither edits the
  setup file. Tested against fakes; an earlier build of `cloud destroy`
  took a GKE target down on a real project and left nothing
  ([remove a stack](docs/stacks/deploy.md#remove-a-stack),
  [destroy a target](docs/guides/infrastructure-file.md#destroy-a-target)).

- **A release candidate's prep pull request takes one command.**
  `scripts/release-prep.sh vX.Y.Z-rc.N` replaces the version where the 14
  files that name the current release name it, adds the changelog heading
  and starts the readiness page's section with the commits merged since the
  previous tag. A heading such as `### Added` that pull requests repeated
  under Unreleased becomes one, with every entry in order. It refuses a
  working tree that is not clean, a branch without the tip of `pre-release`
  and a version that does not follow the current one. `make
  release-versions`, and a CI job on every pull request, fail when those
  files name different releases.

### Changed

- The OpenWork examples deploy openwork-ee 0.18.79. The accept, adjust and
  replace levels use the description the chart now carries. The full
  example keeps this folder's copy, the same with Workbot's Ingress added.
  Mail is one `EMAIL_URL` and the update feed is the chart's. The run of
  2026-12-09 (Los Angeles) on Google Cloud is recorded in
  [verifying stacks](docs/stacks/verification.md#run-on-google-cloud-december-9-2026):
  the update from 0.18.78 to 0.18.79 through the signed feed, and 0.18.79
  on Cloud SQL and Memorystore with verified TLS.
- **Agents and scripts wait with one command and read JSON.** In the real
  runs on Google Cloud (2026-12-04 and 2026-12-10), agents looped with
  `sleep` waiting for a cluster, an apply, a rollout or an update, read
  words meant for a person, and put long command sequences together by
  hand. Some sessions may not poll at all.
  - `differently wait` blocks until a condition holds, then exits 0. It
    exits 1 when the condition cannot hold without a person and 2 when
    `--timeout` passes first. The conditions are `healthy STACK`,
    `version STACK VERSION`, `address ADDRESS` (HTTPS with a valid
    certificate), `update STACK [--since]` and `cluster TARGET`. Each
    reads what another command already reads, the same way: a stack's
    release and services as `update` reads them while it watches, its
    update record, and a cluster's `/readyz` as the console asks it. It
    prints a line on standard error when the reading changes.
  - With `-o json`, `wait`, `status`, `diff`, `apply`, `chart check`,
    `doctor`, `cloud diff`, `cloud apply` and `cloud estimate` add `ok`,
    `exit`, `reasons` (a stable `code`, `text` and `subject`) and `next`
    (commands to run) beside their own fields. `apply`, `cloud apply` and
    `doctor` had no JSON before. `apply` and `cloud apply` now print their
    words on standard error and one answer on standard output. `status` and
    `cloud estimate` stay arrays, with the fields on each element. Every
    field they printed before is still there.
  - `scripts/e2e/gcp-stack.sh PROJECT REGION` is a guarded runbook for a
    trial: `cloud estimate`, `cloud diff`, `cloud apply`, `wait cluster`,
    the stack's `diff` and `apply`, `wait healthy`, `wait address`, then
    `status`. It asks before each billable step, and checks that the
    setup file has exactly one target with that project and region.
    `aws-stack.sh` and `azure-stack.sh` do the same. For teardown, it
    points to `differently remove` and then `cloud destroy`, each a
    reviewed step.
  - `cloud apply` without `--yes` exited 0 after printing its plan, so a
    script took the plan for a change. It now exits 3 when there was
    something to apply. So do `apply` and `update`, when a change needs
    downtime that nobody accepted, and `cloud ingress` and
    `setup install prepare` without `--yes`. Exit 0 always means it was
    done.
  - `status -o json` gives each newer version that waits for a person as
    a reason with `update`'s code and its commands in `next`, and
    `doctor -o json` lists the setup file's sign-ins in `signIns`, each
    one that fails a `sign-in-failed` reason with its fix in `next`.
    `apply -o json` gives what its "Next for stack" lines say, by stack,
    in `open`, as `status -o json` does.
  - `differently version` prints what `--version` does, with the commit;
    `-o json` gives `{version, commit, go, os, arch}`. Agents try the
    command first.
  - The [agents guide](docs/guides/agents.md) and the agent skill teach
    `wait` and JSON instead of loops, and `diff --stack` and
    `apply --stack` for one stack: without it every run pulls every
    stack's chart and plans every stack's needs with `tofu`.

### Fixed

- **An update no longer restarts services Helm just replaced.** After a
  Secret change, apply and update restarted every workload so it read the
  new Secret, even one the upgrade had just rolled: a second outage of a
  few seconds on an update that changed the version. A workload whose pod
  template the upgrade changed is no longer restarted
  ([deploy](docs/stacks/deploy.md)).
- **A key the chart no longer reads leaves the stack's Secret.** After
  OpenWork 0.18.79 moved its mail settings to `EMAIL_URL`, `SMTP_HOST`,
  `SMTP_PASS`, `SMTP_PORT`, `SMTP_SECURE` and `SMTP_USER` stayed in the
  Secret. On a cluster each Secret now records the keys Differently wrote
  there (`differently.dev/written-keys`); `diff` lists a written key the
  description no longer reads as removed, and `apply` takes it out once
  the new version has rolled out, or, in `differently update`, once it
  stayed healthy, since a rollback runs the old version. It goes from
  `kubectl apply`'s copy of the Secret in
  `kubectl.kubernetes.io/last-applied-configuration` too. A key Differently
  generated is kept and named once, and a key in neither record is left. A
  Secret from before the record keeps every key, and the first apply says
  which ones the description does not read and how to take them out.

- **On Amazon ECS, Cloud Run and Azure Container Apps a key the chart no
  longer reads goes too, after the rollout.** Each keeps the record of
  written keys where it keeps the record of generated ones: the stack's
  Secrets Manager secret on ECS, the release record on Cloud Run and
  Container Apps. `apply` takes a stale key away once every service runs
  on its new revision, and `differently update` once the new version
  stayed healthy. ECS writes a new version of the stack's secret without
  the key, Container Apps deletes the key's Key Vault secret (the vault
  keeps it 7 days, and a later version that writes the key again recovers
  it first), and Cloud Run destroys the key's Secret Manager secret, for
  good (an apply that targets only that key's secret). Before taking a key
  away, Differently reads the record again and takes only a key it still
  names as written and not generated, and only while the services run
  what that apply rolled out: after another apply or a rollback it leaves
  the key and the next `apply` decides. A key in no record stays, and so
  does every key of a Secret the description no longer has. On Cloud Run
  this also ends a worse loss: the configuration destroyed a key's secret,
  every version with it, as soon as no container read the key, in the
  first step of the rollout, before the services had moved, for a
  generated key as well, and for every key of a Secret the description
  dropped. A key's secret now stays until Differently takes it away, and a
  generated key's stays for good. On ECS a change to the records alone no
  longer restarts the services, and a Secret the description drops keeps
  its keys in the stack's secret. On Container Apps writing a key again
  waits briefly when Key Vault is still recovering its deleted secret.

- **A stack applies into a namespace someone else made, with a role that
  covers only that namespace.** Someone given the `edit` or `admin` role in
  one namespace could not apply a stack there: `apply` patched the
  Namespace, which belongs to no namespace, and listed the cluster's
  storage classes, and both were refused. `apply` now creates the namespace
  only when it is missing and leaves one that is there as it is. When it
  may not list storage classes, it says so, goes on, and names the
  `kubectl get pvc` that shows a disk waiting for a class. When the cluster
  refuses a request, `apply` and the install wizard now print what it
  refused (the user, the verb and the object), where the updater's install
  used to say only "exit status 1" because its input holds a Secret. That
  refusal also says why the in-cluster updater needs a cluster admin once
  (its ClusterRole, and a Role that grants everything in the namespace) and
  that `updates.runner: external` is the way without one. The updater's
  ClusterRole no longer patches its namespace; it only reads it. Once the
  updater is there, `apply` gives its Role and ClusterRole again only when
  they change or `diff` finds one missing or changed in the cluster, so a
  person with `edit` can change the stack; when they are given again,
  `diff` asks the cluster with a server-side dry run and stops the
  stack before Helm runs if it is refused. When a step fails after the
  stack was deployed, `apply` says what was already done instead of "the
  rest is unchanged".
- **`diff` sees when the in-cluster updater lost its rights.** A deleted or
  edited Role, ClusterRole or binding of the updater, or its
  ServiceAccount, left `diff` saying the stack matched while every run of
  the updater failed in its Job's log. `diff` now reads those objects and
  names each one that is missing or whose rules, role or subjects differ,
  and `apply` puts back what it gives. A binding given another role is
  deleted and made again, since Kubernetes refuses to change a binding's
  role in place. What the kubectl context may not read is left uncompared.
- **`diff` after a rollback asks for no second apply.** `helm
  rollback`, which an update that does not stay healthy runs, describes the
  revision it makes as "Rollback to N" and records no chart source. `diff`
  read the source from that description and showed "chart source:
  (previous source unrecorded) → …" with one change to apply, even when
  nothing differed. It now follows the rollback to the revision it went
  back to and takes that revision's source.
- **The local console shows what runs from a setup file no project owns.**
  Under **Setup files on this machine**, each file now lists its
  applications, and each one has a status dot with the words a project's
  status uses, the chart version that runs and its ready replicas, read
  again every ten seconds (every two while a deployment is in progress).
  **Installation** shows the same line on each application. The console
  reads each stack at once with a bound, through the same read a project's
  plan gets, changes nothing and writes nothing beside the file, and says
  why when it cannot read one (no `kubectl` or `helm`, no kubectl context,
  a sign-in to renew, a cluster that did not answer). A project still never
  claims a hand-written file. **Summary** no longer says "Create your first
  project" while such a file deploys applications: they come first, and
  **New project** follows them.
- **Cloud resources says why a Google Cloud project could not be scanned,
  and removes the blocker.** Every project used to read "Could not read
  Cloud Asset Inventory" and show nothing, even a GKE cluster Differently
  had just created. The scan now tells a turned-off Cloud Asset Inventory
  from an account that cannot search the project and from anything else,
  which it quotes. Where the API is off, the local console offers "Turn on
  Cloud Asset Inventory in PROJECT", asks first, runs `gcloud services
  enable cloudasset.googleapis.com` only for a Google Cloud project the
  latest scan found it off in and as that scan's account, with the command
  built by the server, then scans again. Until it can be read, the scan
  reads GKE clusters, Cloud SQL instances and VPC networks directly, keeps
  those with Differently's labels or names, and marks the project's
  coverage partial. `differently cloud inventory` prints the same command.
- **A missing, expired or too narrow sign-in is named, with the commands
  that fix it.** `diff`, `apply`, `update`, `status` and the local console
  used to stop on a tool's raw error. Now:
  - Before a stack is read, its target's cloud CLI is asked for a token,
    with the target's account, tenant or profile. An expired `gcloud`, `az`
    or `aws` sign-in stops that stack before any chart pull, Helm call or
    OpenTofu plan, and the stack says `gcloud auth login` (or
    `gcloud auth login <identity>`, `az login --tenant …`,
    `aws sso login --profile …`).
  - A registry's 401 or 403 to a chart pull, a version range's tag list or
    an image says which case it is:
    - no `registry` is given and the chart is private;
    - the given sign-in was not accepted;
    - the given sign-in may not read the package.
  - On `ghcr.io` the message adds the `gh auth refresh -h github.com -s
    read:packages` command and the commands that fill the setup file's
    `registry:` references. It names the references, never the token.
  - `diff -o json` and `status -o json` carry a `signIn` object with the
    commands, for agents.
  - The console shows the problem and the commands apart, in a stack's
    review and on its chart, beside a cluster's Sign in button, and on an
    application of a setup file no project owns.
  - `differently doctor` checks each target's sign-in and each registry
    reference of the setup file.
  - A Kubernetes refusal says who may not do what in which namespace and
    what a cluster admin runs: the built-in `edit` role only for `apply`
    and `update`, and only in the stack's own namespace; read access to
    Helm's Secrets for `diff`, `status` and `update --check` (the built-in
    `view` role reads none); in any other namespace only the refused verb
    on the refused object, or nothing; a cluster admin's step for objects
    that belong to no namespace; and for the updater in the cluster, that
    `diff` names its missing Role or binding and `apply --stack` puts it
    back. It says when the stack's namespace does not
    exist, or that the context cannot tell, and then starts with the
    command that makes it. `differently cloud ingress` no longer cuts the
    refusal to 100 characters.
  - GKE's own hint, the Cloud IAM permissions that would also allow a
    refused Kubernetes request, is kept in that message.
  - A state bucket the sign-in may not use names the refused account and
    the permission the cloud quoted, and gives the roles on that one
    bucket and the command the project's owner runs. The old advice to
    remove the bucket is gone: it holds the target's state.
  - The updater in a GKE cluster whose Workload Identity binding is gone
    records that it could not take its Google service account, and that
    `diff` and `apply` put the binding back, instead of "gcloud crashed
    (MetadataServerException)". `diff` names that binding, and every
    other IAM binding a plan makes, by its role and member.
  - `differently cloud inventory` with an account that sees no Google
    Cloud project says that listing one needs `roles/browser` and
    searching it `roles/cloudasset.viewer`, instead of "No accessible
    scopes returned."
  - `diff` renders the chart with the stack's values and refuses a stack
    whose ClusterRole, CustomResourceDefinition or other cluster-wide
    object the context may not create (`kubectl auth can-i`), before
    `apply` writes the stack's Secrets and then stops at `helm upgrade`.
  - A cloud CLI that could not reach the cloud (DNS, a proxy, "Max retries
    exceeded") stops the stack with the CLI's whole first line and no
    login, instead of being taken for an expired sign-in.
  - A `ghcr.io` password that is a GitHub OAuth token (`gho_…`, what
    `gh auth token` prints) gets a line in `diff` when it is about to be
    written. The line says the pull Secret (or the container service's
    registry secret) would hold a token that reaches whatever that gh
    sign-in can. It links to a token with only `read:packages` and gives
    `read -rs NAME && export NAME` to pass one without echoing it. Only the
    prefix is looked at.

  Found on Google Cloud, where the private OpenWork chart answered only
  `403: denied`.
- **A stale registry sign-in on the machine no longer breaks a chart
  pull.** Helm read the sign-ins saved in its own registry file and, from
  Helm 4, in Docker's. A refused `ghcr.io` sign-in saved there was sent
  even for a public chart, and the pull failed until
  `HELM_REGISTRY_CONFIG` was emptied by hand. Every chart pull now reads a
  registry file made for it, holding only the stack's own sign-in, or
  none. `DOCKER_CONFIG` points at the same folder, and the folder is
  removed after the pull. This was checked against Helm 4.2.3 and a local
  registry that logs the sign-in it is sent.
- **The website names a new release as soon as it is published.** The site
  run that merging a release prep pull request starts finished before the
  release existed, so the website kept the previous release's pages and
  install guide until someone ran the site workflow by hand, as after rc.8
  and rc.9. The release workflow now publishes the site once the archives
  and images are out.
- **A first Cloud SQL for MySQL on Google Cloud is created.** The recipe
  read the instance's DNS name, which its private zone and verified TLS
  need, through a data source named by the instance. The first plan read
  an instance that was not there yet and stopped with
  `ow-…-database not found`, so `diff` and `apply` of any stack with a
  managed MySQL on Google Cloud failed until the instance was made some
  other way. The name now comes from the instance the module returns: the
  first plan leaves it unknown until the instance exists, and a later
  change to the instance does not replace the zone. Found by OpenWork
  0.18.79 on GKE on 2026-12-09.

## [0.1.0-rc.9] — release candidate

### Added

- **An agent knows how to adopt Differently.** The
  [agents guide](docs/guides/agents.md) (`/agents.txt`) starts with which
  option fits a person, what costs money and needs their yes, and what
  each option needs from them as credential references. It has tasks with
  checks for deploying a stack on a cluster or with no cluster, automatic
  updates, a DNS entry for the stack's domain, and the GitHub Actions
  workflow of `differently setup ci github`: when to use it, the trust and
  repository secrets it needs, and what runs on a pull request and on a
  merge. The same guidance is an
  [Agent Skill](https://agentskills.io/specification),
  [`skills/differently/SKILL.md`](skills/differently/SKILL.md), served at
  `/skills/differently/SKILL.md` for people to add to Claude Code or any
  agent that reads skills. The site build fails when one of these pages
  names a `differently` command or flag the CLI's help does not list, or
  when the skill breaks the specification.

### Fixed

- **`differently cloud estimate` no longer prices a cluster a target never
  gets.** A target whose stacks all run on its cloud's container service
  was priced as two nodes and a control plane (about USD 353 a month on
  AWS, 660 on Google Cloud), though `cloud apply` creates no cluster there.
  Each target is now priced as `cloud apply` places it and says which rule
  decides: a cluster's nodes, or the NAT gateway of the network Differently
  creates on AWS. A stack on a container service adds its services, sized
  from its chart as Helm renders it, and the load balancer its public
  address creates, with the same rates and code as a project's Costs tab
  in the console. A chart that cannot be rendered leaves its services named
  as unpriced and the total a subtotal. `-o json` gives each target's
  parts.
- **The CLI reference lists every command.** It listed only
  `differently` itself, since the top-level help groups its commands under
  titles of their own; it now has all 182 pages of help.

## [0.1.0-rc.8] — release candidate

What ran: tests against fakes of each DNS provider's API (Cloudflare,
Vercel, Route 53, Cloud DNS, Azure DNS) and of each platform, and Route 53
through the real AWS CLI against a local endpoint; the chart check against
OpenWork's chart with the real Helm. No record has been
written to a public zone, and no certificate issued through these records.

### Added

- **A DNS entry can name a stack.** `stack: NAME` in a `dns` entry writes
  every record the stack's public addresses need in that zone, read from
  where the stack runs: on a cluster the address each Ingress of the
  release got, on ECS on Fargate ACM's validation records and the load
  balancer, on Cloud Run the load balancer's address, and on Container
  Apps the `asuid` TXT record with Azure's verification ID and the CNAME to
  the app or the A record to the environment. `host` picks one of the
  stack's addresses, and a host outside the zone is listed with the
  reason. `differently cloud dns diff` shows each record with why it is
  needed and what happens next; one review covers them all, and `apply`
  still reads the provider again, writes only with that review, never
  deletes a record and leaves proxied and provider-managed records alone
  ([point a zone at a stack](docs/guides/dns.md#point-a-zone-at-a-stack)).
- **TXT records and the zone's apex.** An entry writes TXT records, quoted
  as each provider stores them. At a zone's apex a host name becomes a
  flattened CNAME on Cloudflare, an ALIAS record on Vercel, and an alias A
  record to the load balancer on Route 53 (`aliasZone` for an address
  entry); Cloud DNS and Azure DNS have no alias to a host name, and the
  entry says so.
- **A part's own Ingress.** A part names the chart values of an Ingress it
  renders beside the application's under `parts.<name>.ingress`. Either
  block may name `tlsSecret`, the value that takes only the certificate
  Secret's name, for a chart that writes the `tls` entry itself.
  Differently sets each Ingress the same way, with a certificate Secret of
  its own (`<stack>-<part>-tls`), and refuses those values under the
  stack's `values`. `differently chart check` matches each rendered Ingress
  to its block and fails a part that is on and renders none
  ([a part's own Ingress](docs/stacks/chart-contract.md#a-parts-own-ingress)).
  OpenWork's description turns on Workbot's Ingress this way, checked
  against its chart at `3b12c56`. Its model gateway still has no Ingress in
  the chart.
- **Records left behind by a stack that moved or was taken down.** A DNS
  entry that names a stack keeps pointing at the address the stack had, and
  a released IP address, load balancer or app name can be given to someone
  else. Differently still deletes no record, and now says so where it
  matters. When a stack moves between platforms, `differently diff` and
  `apply` name each DNS entry that names it, with how its records are
  repointed. When a stack's platform holds nothing of it any more (no
  Ingress of its release, no certificate on ECS, no recorded host on Cloud
  Run or Container Apps), `cloud dns diff` says the entry's records may
  still point at the old address and which of the provider's tools remove
  them. The same applies when the stack is taken out of the setup file
  while an entry still names it
  ([when a stack moves or is taken down](docs/guides/dns.md#when-a-stack-moves-or-is-taken-down)).
- **Whether a DNS entry's records still match.** `differently status` lists
  each DNS entry that names a stack under that stack. It reads the entry as
  `cloud dns diff` does, and says whether every record matches, differs,
  waits for an address, or could not be read. It exits 1 when records
  differ. A provider it cannot read, with no token or sign-in, is unknown,
  and never a failure of the stack. The local console's component details
  show each entry's records the same way, with the `cloud dns diff` and
  `apply` commands to run, and write nothing. The diff job that
  `differently setup ci github` writes runs `cloud dns diff` for each entry
  whose zone its identity already reads: Route 53 with the target's
  profile, Cloud DNS in the target's project, Azure DNS in its resource
  group. It posts the result under the stack's diff. Cloudflare and Vercel
  need a token any pull request could read, so they are left out, and the
  command says what each left-out entry would need
  ([see whether the records still match](docs/guides/dns.md#see-whether-the-records-still-match)).
  Tested against a fake Route 53 and cluster. Not run against a real zone
  or on GitHub.
### Changed

- **On ECS on Fargate one DNS review covers a stack's records.**
  `differently apply` makes the stack's own Application Load Balancer with
  no listener right after the base, before it waits for ACM, in a
  configuration of its own (`stacks/NAME/ecs-load-balancer.tfstate`). It
  prints the load balancer's address with the validation records, and a
  DNS entry that names the stack writes both in one review while `apply`
  waits. The HTTPS listener stays in the services' configuration and is
  added once each certificate is issued, so nothing answers before then.
  The load balancer is billed from when it is made. A stack with no host
  left, or whose rules move to a listener the target names, loses its own
  load balancer after the listeners come off it, and so does a removed
  stack. A listener the target names is unchanged: there is no load
  balancer of the stack's own
  ([on Amazon ECS](docs/stacks/deploy.md#on-amazon-ecs)).
- **A need may not be called `tls` or `pull`.** Its container's Secret,
  `<stack>-<need>`, would take the name of a Secret Differently writes.
- **`replace` is a list** of the values existing records have now, one per
  record the entry may change. A value no record has is refused. When
  records have other values, `cloud dns diff` names every one with its
  current value and prints the `replace:` line that reviews them all,
  ready to paste. A record of another type in the way, such as a CNAME
  where the stack's new platform needs an A record, is named with its
  value, for the provider's own tools to remove.
- **Cloud Run and Container Apps record their hosts.** The record `apply`
  keeps beside the state now holds each host, and on Cloud Run the load
  balancer's address, which a DNS entry reads. A stack rc.7 applied has
  them once an apply changes it.

## [0.1.0-rc.7] — release candidate

What ran, for everything below that touches a cloud: tests against fakes of
each cloud's tools (`aws`, `gcloud`, `az`, OpenTofu) with the real Helm, and
generated Terraform that passes `validate` with OpenTofu and Terraform. One
stack has run in a real cloud account, on a cluster. It was OpenWork
0.18.76 on Google Cloud on 2026-12-04, before the changes below
([the run](docs/stacks/verification.md#run-on-google-cloud-december-4-2026)).
Nothing here has run on AWS or Azure, and no stack has run with no cluster
in a real cloud account.

### Added

- **An application with no Kubernetes cluster.** A stack runs on its
  target's cluster or, when the target has none, on the cloud's own
  container service: Amazon ECS on AWS Fargate, Google Cloud Run or Azure
  Container Apps. The chart stays the one description of the application.
  Differently renders it with Helm and turns what it renders into the
  service's own resources
  ([deploy with no cluster](docs/stacks/without-a-cluster.md),
  [where a stack runs](docs/stacks/platforms.md)).
  - **Choosing.** `runsOn` in a stack names the platform: `cluster`, `ecs`,
    `cloud-run` or `container-apps`. Left out, the rules choose, and
    `differently diff` prints `runs on:` with the rule that chose.
    `differently chart check` says for each platform whether the chart can
    run there and names each object that keeps it off, and
    `differently discover` says whether each signed-in account can use its
    container service.
    A stack's `egress` keeps it on a cluster, and a version range does
    not. A stack is judged with its own profile and parts, so a part only
    some platforms can run keeps from the others the stacks that turn it
    on, and no other stack. OpenWork's runner part, and Workbot and its
    computers, which need it, run on a cluster or on ECS and are refused on
    Cloud Run and Container Apps.
  - **What the chart becomes.** A Deployment is an ECS service, a Cloud Run
    service or a container app, running the image by its digest. The
    migration runs once before the services change, and a failed one leaves
    the old version serving. A CronJob is a schedule of the cloud's own,
    with its `timeZone` and `suspend`. A HorizontalPodAutoscaler on CPU is
    the service's own scaling. A volume one pod writes is EFS, Filestore or
    an Azure file share, backed up daily and kept `storage.backupDays`
    days, 7 when left out, and `diff` shows a change of the days. The
    chart's Services keep their names inside the stack.
  - **Addresses.** Every Ingress host gets a public address and a
    certificate the cloud manages. On ECS that is an Application Load
    Balancer of the stack's own with ACM, or rules on a listener the target
    names. On Google Cloud it is one external Application Load Balancer. On
    Container Apps it is a custom domain, with a route configuration when a
    host's paths go to several apps. `apply` prints the DNS records to make
    and makes none.
  - **Secrets.** A stack's Secret values go to Secrets Manager, Secret
    Manager or a key vault of the stack's own, written from a file only the
    user may read and never into Terraform's state, a command line or a
    log. A Secret the chart mounts as files, such as a need's certificate
    authority, is mounted by each service's own means. The stack's
    `registry` sign-in is kept in the same store, and `diff` says when it
    is first written and when it changed, naming the registry alone. On
    ECS it goes only to the containers whose image is on that registry.
  - **One reading on all three.** Limits alone size a container, a path
    with `pathType: Exact` is not a prefix, an emptyDir is shared by the
    pod's containers, and a note of the translation is printed with a
    change and is never one. A path other than `/` whose `pathType` is
    neither `Prefix` nor `Exact` is refused. A container's `workingDir`
    and an envFrom `prefix` are carried. Container Apps has no setting for
    a working directory and refuses one. A CronJob's
    `concurrencyPolicy: Forbid` or `Replace` is noted, not kept, because
    every container service starts a scheduled run while the last one runs.
    What a chart asks that a container service cannot keep is kept in
    another form or refused by name, never ignored
    ([the list](docs/stacks/platforms.md#what-each-container-service-does-not-take)).
    A volume mount's `subPath` is kept on Container Apps and refused on ECS
    and Cloud Run. A native sidecar, a second migration Job and a stack's
    `ingress` off a cluster are refused. A Deployment with `strategy:
    Recreate` is kept on ECS and shown as `downtime: rollout` on every
    change, so a person accepts each one. On Cloud Run and Container Apps
    it is refused when it mounts a PersistentVolumeClaim, and otherwise a
    note says old and new overlap.
  - **Removing.** No command removes a stack, and taking one out of the
    file removes nothing. Each platform's removal, which no command calls
    yet, keeps what holds the stack's data: its secrets, its volumes and
    shares with their backups, its buckets and its logs. On a cluster the
    chart's volumes are set to be retained before the release is
    uninstalled.
- **A target without a cluster.** A target gets a cluster only when
  something needs one: OpenSandbox, a stack that runs on the cluster, or a
  cluster it already has. Otherwise `differently cloud apply` gives it its
  state bucket and a network, its own or one the file names, and no cluster.
  `cloud diff` says which a target gets and why. For a target that gets a
  cluster, it says what to take out of the file to stay off one
  (`offCluster` in `-o json`). Apply never removes a cluster. On Azure a
  target's own network has the Container Apps subnet with a cluster or
  without, so a stack with `runsOn: container-apps` can run beside a
  cluster. A cluster made earlier gains the subnet at its next
  `differently cloud apply`, and `cloud diff` says so. A target may name
  pieces it already has under `existing` (an ECS cluster, an HTTPS listener
  and its rule priorities, a Container Apps environment), which diff reads
  back before anything is created and Differently never changes
  ([guide](docs/guides/infrastructure-file.md#a-target-without-a-cluster)).
- **Databases, caches and buckets with no cluster.** A stack's managed
  needs join the network `cloud apply` recorded for the target, with a
  cluster or without one. On ECS the needs let in the stack's own security
  group alone. On Azure a MySQL server goes in the subnet the target
  delegates to it (`network.mysqlSubnet`). A trial (`profile: evaluation`)
  on a container service takes each managed need at its smallest size, and
  `provider: container` is refused there with the reason
  ([the network](docs/stacks/platforms.md#the-network)).
- **The stack identity.** Each stack has one identity on its target's
  cloud, which each managed need grants on its own resource. It is an IAM
  role, a Google service account or a user-assigned managed identity. A
  container service attaches it to everything the stack runs, and `diff`
  names the right whoever deploys needs on it. On a cluster it is federated
  to the service account the chart names (`serviceAccount.value` in
  `stack.yaml`) through EKS Pod Identity or Workload Identity Federation
  for GKE, so the application may use the cloud's SDK instead of a key
  ([the stack identity](docs/stacks/platforms.md#the-stack-identity)).
- **A health job and `differently status`.** `apply` puts one scheduled job
  on each target whose stacks run on a container service. Every 15 minutes
  it reads each stack's health and writes it to the target's state bucket.
  It reports to nothing outside the account, and its identity may read the
  platform and write only those records. For a stack with a version range
  it also fetches the stack's signed feed, checks it as `differently
  update` does, and says when an update is ready: **Update ready: 1.5.0
  (1.4.2 runs)**, in `differently status` and the console's Health tab. It
  has no deploy rights and takes nothing, and a feed it cannot fetch or
  trust is the reason given, never "up to date". Its rights are declared,
  shown by `diff` under `health job/<target>` and approved by a person's
  `apply`. A release that needs more stops and says so, and reading a
  stack's update record is one of them. `differently status` prints
  each stack's health from those records, or from the cluster, exits with
  an error when one is not healthy, and says when the job has stopped
  writing. Not built: removing the job, and making it from a bootstrap's
  runner ([the health job](docs/stacks/platforms.md#the-health-job)).
- **Updates of a stack on a container service.** A stack on ECS, Cloud Run
  or Container Apps with a version range is updated by `differently
  update`, or by `differently update --due` on a schedule of yours with
  `updates.runner: external`, through the same steps as on a cluster: the
  signed feed and the chart's digest in it, the range and the window, a
  person's word for downtime, then the platform's own rollout, health watch
  and rollback. Going back is safe, on every platform, when the chart has
  no migration or says its migration can be undone. The update record is
  kept beside the stack's state in the target's bucket
  (`stacks/<stack>/updates.json`). Differently runs no updater in the
  account. `updates.auto` with the default `runner: cluster` is refused on
  a container service, with `runner: external` and `runsOn: cluster` named
  as the two ways on, and is never given a cluster. The target's health
  job says when an update is ready. Not built: the updater as the
  container service's own scheduled job
  ([updates](docs/stacks/platforms.md#updates)).
- **Images by digest.** `differently diff`, `apply` and `update` resolve
  every image a stack's chart runs to a digest through the registry's API,
  with the stack's own `registry` sign-in sent to that registry alone, for
  the architecture the platform runs. A missing image, an unreachable
  registry or a tag that moved between `diff` and `apply` stops the stack
  and names the image. ECS, Cloud Run and Container Apps deploy the
  digest. On a cluster `diff` shows it and Helm still deploys the tag
  ([guide](docs/stacks/deploy.md#images-by-digest)).
- **Downtime is shown before apply.** `diff` says on a `downtime:` line,
  and in `-o json`, when a change stops the application for a while: a
  migration the chart marks `rolling: false`, a move between platforms, or
  a rollout that cannot keep the old version serving. `apply` asks at a
  terminal and otherwise refuses without `--accept-downtime`. The local
  console shows it and refuses, and the updater never takes it. A stack whose
  platform cannot say what runs is refused, not assumed new
  ([guide](docs/stacks/deploy.md#downtime)).
- **`differently render` and `apply --from`.** `differently render STACK
  --out DIR` writes what `apply` would do for one stack, on whichever
  platform it runs on: each OpenTofu configuration with its variables,
  Helm's values and manifests on a cluster, and `steps.yaml`, the steps in
  order. No file holds a secret value, and the same stack renders the same
  bytes. `differently apply --from DIR` applies the folder, edited or not,
  in apply's order and with its checks, and refuses a folder the stack no
  longer renders to. A render touches nothing outside its folder
  ([render](docs/stacks/render.md)).
- **Stacks deploy from GitHub Actions.** `differently setup ci github`
  marks each stack with `ci:` (one repository, and the branch whose merges
  are applied) and writes `.github/workflows/differently-stacks.yml`. A
  pull request runs `differently diff` and posts it as a comment, or the
  start and the end of a diff too long for one. A merge runs
  `differently apply`. A change that needs downtime waits for a person to
  run the workflow with **accept downtime**
  ([guide](docs/stacks/ci.md)).
  - **Signing in.** Each job signs in with GitHub's OIDC token, and no
    cloud key is stored. Diff signs in as an identity that trusts the
    repository's pull requests, and apply as one that trusts only the
    branch, never a wildcard. That is an IAM role on AWS, a workload
    identity pool and service account on Google Cloud, and a managed
    identity with a federated credential on Azure. The command prints the
    trust, or creates it with `--create`, and prints the rights to give. It
    grants none.
  - **The diff identity reads no secret value and writes nothing.**
    `differently diff --no-state-lock` plans without the state's lock, so
    it only reads the state bucket. A target whose stacks may run on its
    cluster gets no diff job yet, because Helm's releases are Secrets. Its
    merges are applied.
    On a container service, where the diff identity may not read a
    stack's secrets or its registry sign-in, `diff` compares everything
    else and ends with **secrets of NAMES were not compared: this identity
    may not read them; apply compares them** (`secretsNotCompared` in
    `-o json`), and `setup ci github` says so when it writes the workflow.
    `apply` as such an identity changes nothing and says so. The diff job
    is given the references of a stack's registry sign-in on every cloud,
    because `diff` compares it with what the platform keeps.
  - **CI or the updater, not both.** The file refuses a stack with both
    `ci` and `updates.auto`, `setup ci github` refuses a stack the updater
    keeps unless given `--move`, and `diff` says which deploys each stack
    on a `deploys:` line. A scheduled `differently update --due` is the
    updater wherever it runs, a GitHub workflow included.
  - **In a GitHub Actions run** a stack is named or changed only when its
    `ci` names that repository, and applied only from its branch. The
    refusal gives the `ci` block to add.
  - `differently diff --stack` and `apply --stack` plan or change only the
    named stacks, and `differently cloud connect` connects kubectl to a
    target's cluster.
  - It is checked with golden workflows that actionlint lints and with
    fake cloud CLIs. It has not run in a real GitHub repository or a real
    cloud account.
- **Managed buckets on Google Cloud and Azure.** An `objectStorage` need is
  handed to the application as S3 fields on every cloud.
  - On Google Cloud it is a private Cloud Storage bucket granted to the
    stack identity, reached over S3 with an HMAC key that a person's
    `apply` makes and keeps in the stack's Secret only.
  - On Azure it is a storage account that takes no key and has no public
    address, with one container. Differently runs Versity Gateway beside
    the stack, signed in as the stack identity, to serve it over S3. The
    gateway is a Deployment on a cluster and one more app on Container
    Apps.
  - A chart's need may list the protocols it speaks, `api: [s3,
    azure-blob]`. One that lists `azure-blob` is given the storage account
    itself, with no gateway and no key, on Container Apps and on AKS when
    every pod runs as the service account the description names with
    Microsoft Entra Workload ID's label.
  - The Azure gateway ran against Azurite, the Azure Storage emulator
    (`make bucket-gateway-check`). No bucket has been created in a real
    account ([a bucket](docs/stacks/deploy.md#a-bucket)).
- **Deletion protection for managed caches**, as the databases have. It is
  Memorystore's own flag and a `CanNotDelete` lock on Azure Managed Redis,
  on in the `small` and `production` profiles. `diff` says on each need's
  line whether it is protected and by what, and when a change lifts it.
  ElastiCache offers nothing, and `diff` says so.
- **A cluster in a network you already have.** A target's `network` names
  an AWS VPC and its subnets, a Google Cloud network and subnetwork (in a
  Shared VPC host project if need be) or an Azure virtual network and its
  subnets. `cloud apply` then creates the cluster there and no network.
  Before creating anything, diff and apply check the network through the
  cloud's CLI, reading only, and refuse it with the command its owner runs
  when the cloud's own requirement is missing. Differently never changes
  the network
  ([guide](docs/guides/infrastructure-file.md#an-existing-network)).
- **Install an Azure target from a browser.** `differently cloud bootstrap`
  prints a Deploy to Azure link and one line of setup for a target.
  Whoever approves it in the portal creates the target's state account, a
  runner that checks the Differently release by its SHA-256 and runs
  `differently cloud apply` inside the subscription, and the runner's
  identity. Its rights are in the target's resource group and on the state
  account. In the subscription it may only register the resource providers
  a target needs, Container Apps' (`Microsoft.App`) among them, with a
  cluster or without. The machine needs no cloud CLI, OpenTofu, kubectl or
  Helm.
  - A target without a cluster has its own template. The runner is a
    Container Apps job that applies the target and then its stacks, as an
    identity that may assign one role, Key Vault Secrets User, to service
    principals other than itself. It carries a stack whose entry holds
    all it needs, a version range or `updates.runner: external` included.
  - Each release declares the runner's and the updater's rights as data
    (`deploy/bootstrap/rights.json`). A release that needs more than was
    approved stops before changing anything and gives the new approval
    link. Neither ever grants itself a right.
  - It has not been deployed in a real subscription, and no ARM validator
    ran. AWS and Google Cloud are designed, not built
    ([guide](docs/guides/infrastructure-file.md#install-a-target-from-a-browser),
    [design](docs/architecture/install-from-a-browser.md)).
- **The updater in the cluster and managed needs.** A stack whose database,
  cache or bucket the cloud runs can be updated by the in-cluster updater.
  `apply` gives its service account an identity on the target's cloud,
  allowed only to read that stack's needs' state, snapshot its databases
  and read their passwords, and `diff` shows it on `updater:` lines. The
  updater runs no Terraform and makes no bucket key, so a version whose
  needs would change waits for a person. A Memorystore cache is still refused
  ([guide](docs/stacks/updates.md#a-stack-with-managed-needs)).
- **The local console follows the stack to where it runs.**
  - A stack opens on the choices Differently made for it, each with one
    reason (where it runs, its services, its network, its identity), then
    what it needs from you. Customize writes each change to the stack's
    entry in `differently.yaml`, how long a container service keeps the
    daily backups of a stack's files included.
  - Where a stack can run is judged by the stack's own profile and parts,
    as `diff` judges it. A part a container service cannot run keeps off
    it only the stacks that turn the part on, and the card names the part
    and the one change. A tick that would take a running stack's container
    service away is refused before it is written.
  - A stack its repository deploys (`ci`) says so on its card and before
    Apply, and **Keep it up to date** is off for it. On a container
    service that switch also writes `updates.runner: external`.
  - The review leads with what it deploys, where, what it creates or
    changes and what it costs, then Apply. The values, the images with
    their digests and what `differently diff` prints wait behind details.
    A saved plan on a container service is offered **Review
    infrastructure** first, until that review finds nothing to change.
  - The project page describes a stack in its platform's own words and
    reads a deployed one on ECS, Cloud Run and Container Apps: its status,
    deployments, timeline and health, with what the page does not read
    named. Its Health tab says the target's health job in the sentences
    `differently status` prints.
  - Costs price a stack on each container service. On ECS they count
    Fargate tasks, the load balancer and the NAT gateway. On Cloud Run they
    count its instances all month and its load balancer. On Container Apps
    they give a range, from every replica idle to every replica active all
    month. Free tiers are named and not subtracted.
  - Practice mode (`differently console --practice`) has a notes example
    to start a project from, and deploys it to a container service through
    the same review and apply as a normal run, on all three clouds.
  - The page says each fact once and keeps how a part is billed under
    details ([guide](docs/stacks/deploy.md#from-the-local-console)).

### Changed

- **Every managed database and cache is reached with its server's
  certificate and name checked**, never with encryption alone. A
  PostgreSQL URL carries `sslmode=verify-full`, a MySQL URL
  `sslaccept=strict`, and a recipe or a description's `tlsQuery` that does
  not check the server is refused before the stack is deployed. `apply`
  reads each service's certificate authorities from the place its
  documentation names and writes them into a Secret key the chart mounts.
  This has not yet run against a real account
  ([verified connections](docs/stacks/deploy.md#a-database-on-your-cloud)).
- **Every `diff`, `apply` and `update` now reaches each image's registry**
  from where it runs, cluster stacks included, to resolve digests. The
  in-cluster updater's pod needs egress to those registries, and a
  registry that cannot be reached blocks the stack, naming the image.
- **A managed bucket's new access key is made before the old ones go.**
  When the stack's Secret has lost the key or the cloud no longer accepts
  it, `apply` makes the new key, writes it into the Secret and restarts
  the services, and only then deletes the identity's other keys. A key
  left over by a failed step shows in `diff`, and the next `apply` deletes
  it.
- **The first words a person reads say both jobs.** `differently --help`
  opens with what Differently does for applications and for sandboxes, and
  lists its commands in four groups. The help of `diff`, `apply` and the
  `cloud` commands says what each does for a stack and for a target without
  a cluster. The local console's tour and home page say what Differently
  does, and New project says what a project holds. The home page's
  first-project card shows until a project holds something. Each state in
  the console says why in a sentence. Three sentences the command line and
  the console say in the same words are reworded: no reading yet from a
  health job, a reading gone stale, and the refusal of an updater that
  needs a cluster. The README, the quickstart, the agents guide, the FAQ
  and the website follow the same copy rules, with no claim changed.
- A stack's bucket and the server's workspace storage read the same rules
  from one place: seven days of soft delete or old versions when nobody
  chose, and unfinished uploads removed after seven days. Workspace
  storage behaves as before.
- The admin app's page of the stacks registered there to be probed is
  titled **Watched stacks**, and says a stack deployed with `differently
  apply` is read in the local console and with `differently status`.
- The full-stack OpenWork example pins openwork-ee 0.18.76, the first
  release whose chart has the settings its `computers` part sets. The
  0.18.75 walkthroughs are unchanged.

### Fixed

- A managed service that keeps one day of backups or old versions says
  **1 day**, not **1 days**, in `diff`, the console and the rendered
  Terraform's comments.
- In the console's comparison of clouds, a long amount wraps beside its
  label instead of running into it.

## [0.1.0-rc.6] — release candidate

### Added

- Automatic updates of an application. A stack's `version` may be a range
  such as `^0.18.0`, and `updates.auto` moves it to the newest version the
  chart author's signed feed allows, inside a window, through the same steps
  as `apply`, then watches it and rolls back when the migration can be
  undone. The updater runs in the cluster as a CronJob, from its image
  pinned by digest, or anywhere as `differently update --due`. A version
  that asks for something new or failed waits for a person:
  `differently update` takes it and `--retry` tries a held one again.
  `differently feed` keeps and signs the feed, with two keys while rotating,
  and the local console has a switch for it ([guide](docs/stacks/updates.md)).

## [0.1.0-rc.5] — release candidate

### Fixed

- A managed database or cache on Google Cloud plans and applies with the `gcloud` sign-in, as clusters do. `differently diff` used to stop with **Terraform has no Google Cloud sign-in** until `gcloud auth application-default login` was run as well.
- An apply of a managed database or cache on Google Cloud turns on the APIs it uses first (Cloud SQL Admin and Secret Manager; Memorystore, Network Connectivity and Service Consumer Management), as cluster creation does. On a project where they were off, the first create failed with **accessNotConfigured**.
- A failed `helm` or `kubectl` step during `differently apply` says why it failed, from the command's `Error:` line. It used to show the command's first line, so a failed OpenWork migration read **Release "openwork" does not exist. Installing it now.**
- A part added to an installed stack gets its own Secret made. `diff` and `apply` used to refuse it, reading the part's new Secret as one that was gone with a never-replace key in it, so OpenWork's runner (`HEADLESS_GRANT_KEY`) could not be added to a running OpenWork. A part's Secret the release already read and that is gone is still refused.
- A cloud sign-in started from the local console is followed to its end. The page used to say "Finish signing in in the window that opened" until **Check again** was clicked; it now moves on by itself when `gcloud auth login` or `az login` finishes, says why when the CLI fails or times out, and offers the provider's sign-in page (`accounts.google.com`, `login.microsoftonline.com`) when the CLI printed one, for when no window opened. A second click while the window waits starts no second sign-in.
- Summary reads a signed-out Azure or AWS CLI as **Sign-in needed**, from what the CLI said, where it said **Couldn’t verify access**.
- Practice mode simulates the AWS sign-in too, from Summary and project setup.
- Practice mode simulates a managed database and cache too (Cloud SQL and Memorystore, Azure Database for MySQL and Azure Managed Redis, Amazon RDS and ElastiCache), where project setup used to say they were not offered. Their review, apply, connection outputs and stored passwords are simulated, with fake values, and deploying the services fills the application's Secret from them. Reading a cluster's outputs no longer depends on the folder it was rendered in.

- The project page read the Helm release `openwork-ee`, the install wizard's name, while deploying an OpenWork plan from its stacks entry installs the release `openwork`. It now reads `openwork`, so a deployed plan no longer shows as not deployed.
- The local console recognises an OpenWork plan that deploys a published release with the `stack.yaml` the chart carries, with no `description` beside the setup file. Once `diff` or `apply` has pulled the chart, the plan's outline is read from that file.

### Changed

- Project setup's Configuration step names each cloud's own managed service, with its logo and why it is the one chosen: **Cloud SQL for MySQL** and **Memorystore for Valkey** on Google Cloud, **Azure Database for MySQL Flexible Server** and **Azure Managed Redis** on Azure, **Amazon RDS for MySQL** and **Amazon ElastiCache for Valkey** on AWS. The managed database is marked **Recommended for production** and the in-cluster one **For trying it out**. The breadcrumb names the project, so the separate back link is gone, and the steps use the page's width.

- `differently console` opens in a window of its own, with no tabs or address bar, using the app mode of an installed Chrome, Edge, Brave or Chromium. It opens a tab in the default browser when there is none or with `--window browser`, and `--no-open` still prints the link. The window is given a code that works once, never the session's token.
- Every screen and step of the local console has a path, such as `/projects/{id}` and `/projects/{id}/add/openwork/provider`, so it can be linked, reloaded and reached with Back and Forward. The `/#…` and `.html` addresses are gone, and an unknown address is a 404 page. The session link works on any page's address; `?wizard=` is removed.

- A project starts from a template in the local console: **Self-host OpenWork**, **Android sandboxes** or **Omarchy sandboxes**, beside **Run sandboxes** and **Custom environment**. A sandbox template plans a cluster with the sandbox runtime and records the Differently template by name with what one sandbox asks for. It maps no image, because none is published for either yet, and the plan and the project page say exactly that.
- An application is configured in its project: the project page has a **Configuration** tab with what the environment is set to, the setup file that holds it and the editor for the application's settings, with **Review** and **Apply**. The separate **Applications** page and its `/stacks` address are gone; a setup file no project owns has the same editor under **Settings**, **Installation**.
- **View setup steps** on a provider opens its steps in place, on Summary and in project setup: a green check for a step that is done, a hollow circle for one still to do and a triangle for one that was tried and refused, each with the reason and the next action. **Check access** shows the same steps with what it found. The Installation page lists recent setup files by folder name, and each settings and inventory page opens with one sentence on what it is for.

- A project's page in the local console has four tabs for one environment. **Overview** says what the project is for and groups what the plan deploys by purpose; each component says whether deploying creates it, runs it on shared infrastructure or connects to one that exists, where it runs, its observed state, what it adds to the month and what is not known. **Deployments** shows the last attempt, the running release (kept in view when a later update fails), component readiness and Helm's revisions. **Costs** shows the estimate of what is deployed, of the saved plan and the difference by component, with quantity, rate and basis, the same plan on each cloud, and a named gap where a price is missing. **Activity & logs** keeps a timeline of plan changes and deployments beside the plan and reads a component's or a revision's recent Kubernetes events and logs on request.
- A project has one environment, the place it runs, shown as one line under its name (**Planned for …**, **Deployed to Google Cloud · us-central1 · cluster …**). The environment menu and **Add to project** are gone; a new project and its environment are created together when the plan is saved, and a second plan for the same project is refused: a second region or a staging copy is its own project. Account, region and cluster can change until something exists there, then where it runs is fixed. A project that already had several plans shows the one deployed (or the first saved) and lists the rest, each with **Make it its own project**.
- Updating a deployed project happens on its page. Changing a setting in **Configuration** lists what the update changes, settings and parts with the monthly difference, above Helm's own review; **Apply** goes to **Deployments**, which follows it to the new revision. **Overview** says whether what is saved is what runs and, when it is not, lists the changes with one action, **Review and deploy**. Each update is a revision with what it changed, in **Deployments** and **Activity & logs**; a failed one keeps the last running release in view and links to its evidence. The page checks again every ten seconds (every two during an update) and shows when it last checked.

- A project's page in the local console has a **Health** tab at `/projects/{id}/health`. It gives one verdict for what runs in the cluster (healthy, under strain or failing), names the component or node that caused it and the next thing to do, and shows each component's CPU and memory in use against its requests and limits, its restarts and out-of-memory kills of the last day, pods waiting for a node, and each node's use against what it can allocate with any pressure condition. It reads the cluster with standard `kubectl` (`top pods --containers`, `top nodes`, `get pods` and `get nodes`), stores nothing and never reads a pod's environment. A cluster with no metrics source gets no usage figures and no Healthy verdict, with how to add one. It does not measure request latency or read a managed database or cache: those stay in each cloud's own monitoring.
- `differently cloud estimate` prints the monthly cluster compute of each target at public reference rates, offline.

### Added

- A description says how its application is told to use TLS: a Secret key `{need: database, tlsQuery: sslaccept=accept_invalid_certs}` gets that query added to the URL when the database requires TLS. OpenWork's description uses it, so OpenWork can reach a managed Cloud SQL for MySQL, which refused its unencrypted connection with **Access denied** in a live rehearsal on GKE.
- A managed Memorystore for Valkey cache hands the chart its certificate authority, read with `gcloud memorystore instances get-certificate-authority`, to a Secret key `{need: cache, field: caCertificate}`. OpenWork's description mounts it through the chart's `customCa`, so OpenWork trusts the cache instead of refusing it with **self-signed certificate in certificate chain**. A need with no certificate authority of its own writes that key empty.

- `differently console --practice` opens the local console in practice mode: the same pages and plan files against simulated clouds, clusters and tools, with a server and simulated capacity inside the command. Sign in, save a plan, apply its infrastructure, deploy services and start a sandbox with nothing created or billed, and turn on failures from **Practice options**. Its files stay in `~/.differently/practice`, apart from a normal run.

## [0.1.0-rc.4] — release candidate

### Added

- Install OpenWork Den 0.18.75 from its official chart and private images on an existing Kubernetes context. The release-specific walkthrough covers MySQL, first-administrator sign-in and a repeat deployment.
- Supply application endpoints from a Cloudflare Worker, a SQLite-backed Durable Object or a Vercel Function through the stack's normal review and apply commands.
- Review authoritative DNS changes on Cloudflare, Vercel, AWS Route 53, Google Cloud DNS and Azure DNS. An application stack can also manage outbound Kubernetes NetworkPolicy rules for selected pods or a namespace.
- The installation summary shows pool health, occupied slots, running allocations and estimated hourly cost. Expand the summary for usage details, price coverage and observations over time.

### Fixed

- Stack upgrades use the chart from the selected repository and refuse prerelease downgrades across irreversible migrations.
- Changing a managed role from a database to another service checks for data loss. Concurrent Terraform or OpenTofu operations apply the plan each operator reviewed.
- Ingress readiness checks the Service type and node ports. IPv6 load balancers receive AAAA record instructions.
- Concurrent installation edits in the console report a conflict so operators can reload the current file.
- Workspace storage offers configurable soft-delete retention on Azure and Google Cloud. AWS shows its fixed seven-day lifecycle.

## [0.1.0-rc.3] — local release candidate

### Added

- Installing the CLI is enough to try Differently. With no server configured and none running on the machine, `differently run` and `differently console` start `differently-server --dev` on loopback for as long as they run and stop it afterwards. A URL or key from a flag, the environment or `differently login`, or `DIFFERENTLY_NO_LOCAL_SERVER`, turns this off. `install.sh` now shows `differently run` and `differently console` as the next steps.
- The install wizard explains why it cannot list clusters (an API turned off, AKS not registered, a missing auth plugin, billing, permissions or an expired sign-in) and offers a step it runs for you: turn on the API, register AKS, install the plugin, connect kubectl, or create a GKE Standard or AKS cluster. `differently setup install prepare` gives the same steps in the terminal.
- The wizard installs OpenSandbox 1.2.0 into a cluster that has none, from charts vendored in `deploy/opensandbox` with Docker Hub images pinned by digest, and stores the generated API key where the plan's runtime Secret expects it.
- `differently.yaml` describes the installation: one version-controlled file, or the same resources split across a folder (`differently config split` / `join`), loaded into one resource model with one owner per pool and for the global policy. `differently fmt`, `config show`, `config generate` and `config migrate` (from the server config, Helm values, setup file and `infrastructure.yaml`) come with it, and `differently config diff` compares two versions resource by resource.
- `differently init`, `open` and `installation` create, select and inspect an installation. Managed setup files live under `~/.differently/installations/`.
- The `infrastructure:` section describes the clusters once, with one target per Google Cloud project, Azure subscription or AWS account. `differently cloud diff` compares it with the clouds; `differently cloud render` writes each target's deployment files (a Terraform configuration per target) into `~/.differently/cache/`, and `differently cloud apply` previews and deploys them, then connects kubectl and installs OpenSandbox. `--add-only` keeps the older behaviour that only creates what is missing.
- AWS clusters are created with the OpenTofu or Terraform you have installed (1.11.1 or later; Differently ships neither), over the `terraform-aws-modules` VPC and EKS modules, in place of a CloudFormation template. `differently cloud diff` shows the tool's plan in plain words and `cloud apply --yes` applies exactly that plan. The state lives in a private, versioned S3 bucket per target, and one tool owns it. Not yet run against a real AWS account.
- Google Cloud clusters are created the same way, with the installed OpenTofu or Terraform run directly in place of Infrastructure Manager, so `--service-account` is gone and `gcloud auth login` is the only sign-in needed. The cluster gets its own network and subnet and its nodes their own service account, and the state lives in a private, versioned Cloud Storage bucket per target. Not yet run against a real Google Cloud project.
- Azure clusters are created the same way, in place of an ARM template and `az deployment sub what-if`. The cluster gets its own virtual network with a subnet for private endpoints, its own identity, and OIDC and workload identity on; the resource group is created when missing and otherwise left as it is. The state is a blob in a storage account in that group, with account keys off. `differently cloud render` writes one format, so `--format` is gone. Not yet run against a real Azure subscription.
- An Azure target's kubectl context is the cluster and the target, such as `differently-azure`, as on AWS, so two Azure targets never share one. A target may name its Entra `tenant`, for people signed in to more than one: it reaches the provider, the state backend and `ARM_TENANT_ID`.
- An Azure cluster comes with the private DNS zone of managed MySQL (`privatelink.mysql.database.azure.com`), linked to its network and listed in the `network` output, so more than one stack in a resource group can have a managed MySQL once stacks read it. Not yet run against a real Azure subscription.
- A first `cloud apply` on a new Azure target no longer depends on a role assignment that takes minutes to apply: the state's container is created through the management API, the first read of the new state is tried again while the role applies, and a pipeline's service principal gets the blob role too. An Azure cluster uses the `stable` automatic upgrade channel. Not yet run against a real Azure subscription.
- AWS joins cloud inventory, cloud secrets and workspace storage alongside Azure and Google Cloud.
- `differently setup workspace-storage` sets soft delete on new Azure accounts and GCS buckets (`--soft-delete-days`, default 7 on both).
- `examples/gallery` holds opt-in workload recipes for the demo gallery: a catalog that validates against `demoGallery`, with every demo disabled until an operator enables it.
- A page that states the desired end state for deploying applications and makes the case for it ([docs/stacks/overview.md](docs/stacks/overview.md)): what an application's author ships, the whole setup file a customer writes for OpenWork, what `apply` does in order, needs, what Differently takes over per cloud, comparisons with other tools from their own documentation, the opinions behind the design, a dated status table and the open questions. Documentation only.
- A stack's managed need joins the network its cluster recorded: on a cluster `differently cloud apply` created, `differently diff` and `apply` read the cluster's state outputs (the VPC, subnets and node security groups on AWS; the network and subnet on Google Cloud; on Azure the private endpoint subnet and the private DNS zone the cluster already linked, so several stacks in a resource group can each have a managed MySQL). A target's Entra tenant reaches a need's Terraform too. A cluster made some other way is still asked of the cloud's CLI.
- `differently chart check DIR` reports where a Helm chart falls short of the [chart contract](docs/stacks/chart-contract.md): the six things a chart must do before Differently can deploy the application in it (secrets from an existing Secret, a bundled database that can be switched off, a migration that runs before the upgrade, a health check on every service, pinned images, and a small description file, `stack.yaml`). It renders the chart with `helm template` and installs nothing. `examples/stacks` holds a minimal conforming chart and the description OpenWork's own chart would carry.
- `stacks` in the setup file: `differently diff` and `differently apply` deploy an application from a Helm chart that meets the chart contract ([guide](docs/stacks/deploy.md)). Apply checks the chart and that the installed version may update to it, creates the namespace, gives each need a connection (MySQL or Redis in a container in the cluster for the `evaluation` profile, or a database you already run, read from an `env:` or `file:` reference), writes one Kubernetes Secret whose generated values are made once and kept, and runs `helm upgrade --install --wait`, so the chart's migration runs before the services change. Applying the same file twice changes nothing. A migration that fails leaves the old version serving, and `diff` then says which version still runs. The chart's own bundled database is always switched off. Checked on a real cluster by `make stacks-check` and a CI job (kind, Helm 4, a test chart of public images). Removing a stack and copying a stored `secret:` reference into Kubernetes remain unsupported. The local console's Stacks page is the same code behind a form ([what it does](docs/stacks/deploy.md#from-the-local-console)): add an application by its chart's address, see the six contract items, one row per need the description declares with the planner's answer (provided, not used, blocked, missing) and its three choices, the description's questions, the Secret keys as credential references, a review that prints what `differently diff` prints for the stack, and Apply for the reviewed plan. A stack's name and keys follow the setup file's own rules. It replaces the page's earlier assumption that every application needs MySQL and Redis. OpenWork's own chart has not been deployed this way.
- A stack's database or cache can be the cloud's own service. With the `small` or `production` profile, `differently diff` shows what the installed `tofu` or `terraform` would create for each need (Amazon RDS or Cloud SQL for MySQL, ElastiCache for Redis) and creates nothing; `differently apply` applies that plan in the cluster's own network, reads the address from the tool's outputs and the password from where the cloud keeps it, and writes the connection into the stack's Secret. Before an update to another chart version it takes a snapshot of the database and names it if the update fails. A change that would delete a database or replace it with an empty one is shown and never applied. Tested against fakes of the tool and the cloud CLI only: not yet run on a real account ([guide](docs/stacks/deploy.md#a-database-on-your-cloud)).
- `differently diff` notices a stack's Secret value that changed where it comes from (a database password the cloud rotated, a database you moved, the variable behind a supplied key) and names the key, never the value; `apply` writes it and restarts the workloads Helm lists for the release, whatever labels the chart uses. The in-cluster MySQL starts on a cloud disk (its data is in a folder of the volume) and is refused on a cluster with no default StorageClass. A managed database on AWS lets in every security group the cluster's nodes carry, a managed need on Azure reads the AKS cluster's network, and the snapshot before an update is taken before the cloud's own changes. Tested against fakes only.
- An application that starts sandboxes gets them from the installation that deploys it. A chart's description declares `needs.<name>: {type: sandboxes}` and maps its `url`, `key`, `organization`, `project` and `template` to chart values and Secret keys (the key to a Secret only). `differently apply` finds or creates the application's project (`applications/<stack>`, or the `organization` and `project` the entry names), makes one key for that project alone, and writes it into the application's Secret. The key is made once: the Secret records its ID, applying again makes no second key, a key that was revoked or lost is replaced with the old one revoked, and taking the need away revokes it. A stack is refused when the installation has no pool, when its address is this machine's own, or when the template it names is not there. No policy is written, so a stack never widens where work may run. Tested against an in-process control plane with a fake cluster, and on a real cluster by `make stacks-check`, where the key from the Secret started a sandbox on the development pool; not run against a production installation ([guide](docs/stacks/deploy.md#sandboxes-for-the-application)).
- A chart may read more than one Secret. `secrets.<name>` in the description, or in a part, names the chart value that takes another Secret's name and its keys; `differently apply` writes it as `<stack>-<name>` and `differently chart check` verifies each like the main one. The check now fails a chart whose pod must read a Secret that neither the chart nor the description provides, which used to be a note. OpenWork's description gains the `runner`, `workbot` and `computers` parts, checked against its chart at `cf47f55`.
- `differently diff` and `apply` no longer read the server for a setup file that only deploys applications: the server is asked when the file names a pool, the policy, a template or an organization, or a stack has a `sandboxes` need. A chart with an optional `sandboxes` need that the stack does not ask for now deploys; it used to be refused.
- The [OpenWork Compose example](examples/release-projects/openwork/README.md) includes a checker for the laptop, accept, adjust and replace configurations. It illustrates an alternative deployment design. The application deployer in this candidate uses Helm.
- The OpenWork guide names the variables the runner reads (`HEADLESS_DIFFERENTLY_*`), not `SANDBOX_GATEWAY_*`.
- The OpenWork example's description (`examples/stacks/openwork/stack.yaml`): the `gateway` part points Den at the gateway's Service inside the cluster and turns on the two tokens it generates (it pointed Den at a public address the chart does not route, and the tokens were never read); a new `mail` part writes the six mail-server keys together, because OpenWork reads an empty `SMTP_PORT` as port 0; only the first administrator may become the organization's owner; and the examples pin `0.18.75`, the newest release, where they pinned one 2,449 commits older than the chart the description was written against. The chart creates no Ingress for the gateway's public address, which the example and its README now say.
- A stack can sign in to a private registry: `registry: {username: env:NAME, password: env:NAME}` in its entry. `differently diff` and `apply` sign Helm in for the one chart pull (`helm registry login --password-stdin`, with a temporary registry file, never the person's own), write an image pull Secret `<stack>-pull` and give the chart its name through the value the description names in `pullSecrets.value`. `differently chart check` requires every pod of such a chart, the migration Job included, to carry the pull Secrets. `diff` shows the Secret as made or changed, never its content. Tested against a fake of Helm's sign-in only ([guide](docs/stacks/deploy.md#a-private-registry)).
- A stack is reached the same way on every cluster. A description's `ingress: {class, annotations, tls}` names the chart values of the application's Ingress, and `differently apply` sets them to the cluster's IngressClass `differently`, the cert-manager ClusterIssuer `differently` and a certificate for every address; `stacks.<name>.ingress: {class, issuer}` names a cluster's own. `diff` refuses a cluster without the class, `apply` says which address the DNS names must point at, and `differently chart check` refuses a chart that ignores the values or exposes a Service of type LoadBalancer. Tested against fakes only ([guide](docs/stacks/deploy.md#how-the-application-is-reached)).
- Stacks, after an independent review: a managed database whose need leaves the file (removed, renamed, or now `existing:`) is never deleted and never passed over in silence, `diff` refuses the stack and says what is still running; `apply` applies only the plan `diff` showed and stops when the tool plans something else; two targets that share a kubectl context (two Azure targets) and a stack that gives both `target` and `context` are refused; an optional `sandboxes` need is left out instead of blocking the chart.
- Stacks, from the same review: a managed database is snapshotted before a change to the database itself (a new size), not only before a new chart version; going back to an older version is refused when the chart says its migration cannot be undone; the in-cluster Redis asks for a password like the in-cluster MySQL, and both get a NetworkPolicy that lets in the stack's namespace only; a long stack name no longer makes a MySQL user past 32 characters; a Secret key built from an address nobody gave is empty, not `https://`; and a need named `this` or `default` no longer takes another need's resources in a plan. Tested against fakes only.
- A description's `rotate` is acted on. `differently apply` records on a stack's Secret which keys it generated. A `rotate: restart` key taken out of the Secret is made again and the services restart. A `rotate: never` key that is gone, or a Secret that is gone, while the application is installed is never made a second time: `diff` refuses the stack and says how to put the value back, since a new one would lose what the old one protects. A `never` key a newer chart version adds is made at that update ([guide](docs/stacks/deploy.md#replacing-a-generated-value)).
- An application can declare object storage as a need. `needs.<name>: {type: objectStorage}` in a chart's `stack.yaml` is a bucket reached over the S3 protocol; it gives `endpoint`, `bucket`, `region` and `pathStyle` to chart values or Secret keys, and `accessKey` and `secretKey` to Secret keys only. A stack meets it with a bucket you already have (`existing:` as a mapping whose two keys are `env:` or `file:` references), with Versity Gateway in the cluster for the `evaluation` profile (one access key, generated once; a NetworkPolicy for the stack's namespace), or on an AWS target with a private, encrypted Amazon S3 bucket and an IAM user limited to it. That user's access key is made by `apply` and kept in the stack's Secret only, never in Terraform's state. Tested against fakes; the Terraform passes `validate` and was never applied. No recipe on Google Cloud or Azure yet ([guide](docs/stacks/deploy.md#a-bucket)).
- The same ingress and certificates on every cluster. `runtime.ingress` in `differently.yaml` makes `differently cloud apply` install the Traefik ingress controller as IngressClass `differently`, cert-manager, and a ClusterIssuer named `differently` (Let's Encrypt over the HTTP challenge, or self-signed), so the same two names work on every cloud. `differently apply` sets them on a stack whose chart describes its `ingress` values ([guide](docs/stacks/deploy.md#how-the-application-is-reached)); on any other chart you set them yourself. What differs by cloud, the load balancer's annotations, is set by Differently. `differently cloud diff` reports the load balancer's address to point DNS at, and `differently cloud ingress --context NAME` shows or installs the same on a cluster Differently did not create (`--cloud` gives its load balancer that cloud's annotations). A release whose install stopped half way, or at an older chart version, is a step again in the next diff ([guide](docs/guides/infrastructure-file.md#ingress-and-certificates)). Run on a kind cluster with self-signed certificates (`make ingress-check`); not yet run on GKE, AKS or EKS.
- The needs engine has recipes for PostgreSQL 17, 18 and 16 on AWS (Amazon RDS), Google Cloud (Cloud SQL, Enterprise edition) and Azure (Flexible Server), with the profiles, overrides and outputs of the MySQL recipes ([design](docs/research/need-recipes.md#postgresql)). OpenTofu and Terraform both validate the rendered files; none has been applied on a real account.
- The needs engine has Redis recipes for Google Cloud (Memorystore for Valkey, token authentication) and Azure (Azure Managed Redis, the service Microsoft recommends now that Azure Cache for Redis is being retired), each with one endpoint and no cluster mode, private networking and TLS ([design](docs/research/need-recipes.md#redis)). The cloud generates the password, Terraform never reads it, and it is fetched with `gcloud` or `az` when the stack's Secret is written. Validated by both tools; not applied on a real account. Google Cloud needs `memorystore.googleapis.com`, `networkconnectivity.googleapis.com` and `serviceconsumermanagement.googleapis.com` enabled; Azure needs the `Microsoft.Cache` resource provider registered.

### Changed

- The install wizard and demo gallery share the local admin's frame, colours and light and dark modes. The ready screen leads with a test sandbox and the connection, and the gallery shows launch progress, the sandbox's facts and its expiry.
- The console's first run explains a missing server or a refused key instead of showing a raw error, picks up a dev server started after it, says "Sign-in expired" for an expired cloud CLI sign-in, and offers Launch a sandbox in a local trial.
- One vocabulary across the docs, the CLI, the screens and the code ([vocabulary](docs/vocabulary.md)). `differently console` opens the local console and prints `Local console:` before its address; `differently summary` is gone, and `differently console -o json` prints the installation summary. The dashboard's Organizations page replaces Tenants. A storage pool is always written in full, and a pool for sandboxes is an execution pool where the two meet. The setup file is the source of an installation, and "project" means only an organization's project: `--setup-file` and `DIFFERENTLY_SETUP_FILE` name the file, `differently installation` shows the current one and `differently installation move DIR` moves a managed one, the local console's page is Installation, and managed setup files live in `~/.differently/installations/` ([guide](docs/guides/installation.md)). `make vocabulary` checks the docs, the screens and the CLI's help.

## [0.1.0-rc.2] — release candidate

### Added

- The local install wizard reviews Azure and Google Cloud deployments and exports the same pinned Helm plan the CLI applies. Cloudflare can host the API Worker on a selected zone and subdomain, with execution in the chosen cloud.
- API v1 preview explains placement and considers capability preferences within operator policy. Project clients use one API and credential across pools.
- Portable workspaces support immutable seeds, verified checkpoints, moves across compatible pools and recovery by stable workspace ID. The operator can configure S3-compatible, Azure Blob Storage or Google Cloud Storage.
- Sandbox demos use authenticated loopback forwarding on supported pools. An explicit gateway action creates a revocable link with expiry.
- Optional OpenWork Den setup uses loopback for the first-administrator session. Public ingress is an explicit choice.

### Changed

- A new Helm installation defaults to one SQLite-backed control-plane pod and one retained persistent volume. Shared PostgreSQL is an explicit choice for multiple replicas.
- Acknowledged pool drains are honored across replicas. The hosted console uses an unprivileged Node runtime image.

The [readiness record](docs/release/v0.1.0-readiness.md) lists the tested configurations and checks required for stable promotion.

## [0.1.0-rc.1] — release candidate

This candidate targets self-hosted installations. The [readiness report](docs/release/v0.1.0-readiness.md) records the environments exercised and the outstanding deployment and upgrade checks.

### Fixed

- Reconciliation cleans up duplicate sandboxes, serializes manual passes on the leader and honors queue deadlines. An operator can record the reason for completing termination when its backend is permanently unavailable.
- TTL changes update Daytona and Freestyle deadlines. OpenSandbox rejects oversized synchronous output and file reads. Remote adapters must agree on the protocol major.
- The local console verifies the reviewed request before applying it and serializes competing submissions. SQLite restricts permissions on restored databases and journals.

### Added

- Single-replica Helm installs can use a file or SQLite store on an existing volume. Offline `differently-server store-copy` copies a stopped installation across durable stores and verifies its audit chain.
- The Python source distribution is named `differently-sdk` and still imports as `differently`. The TypeScript source package is `@differently/sdk`.
- Local cloud inventory and cloud-secret commands use the workstation's provider credentials. Cloud mutations are outside the candidate's supported release scope.

- `differently summary` opens the self-hosted deployment summary. Use
  `-o json` for a single snapshot. The built-in dashboard and hosted console
  also open on service health and pool capacity. The summary includes regions,
  private and external pool counts, and configured slots when reported. The local
  menu links directly to the management and monitoring pages the CLI key can use.

### Removed

- Removed the unenforced tenant quota field `poolBudgetsPerHour`. Before upgrading, remove it from API requests, server config, setup files and Helm values. Existing stored quotas remain readable. Pool-level monthly budgets continue to control placement.

### Changed (documentation)

- The setup-file guide and the roadmap record a run against a real stack:
  on 2026-11-27 the released `v0.1.0-alpha.9` CLI applied a file to the
  released Docker host stack, and a sandbox ran from the applied template in
  the applied project. The November 30 source rehearsal also exercised PostgreSQL and `--prune`.
  Applying to a hosted provider remains a candidate check.

## [0.1.0-alpha.9] — 2026-11-27

Ninth alpha, published as a GitHub pre-release. Not for production. One
subject: an installation's setup as a file in the repository.
`differently.yaml` holds the pools work may run on, the placement policies,
the templates, and the organizations with their projects and quotas.
`differently diff` says what differs between the file and the server,
`differently apply` makes the server match, and applying again changes
nothing. `differently console` shows the same comparison on its page, with
a button that applies it.
Nothing in `differently-server` changed since 0.1.0-alpha.8: the commands
use the admin API that release already has, so the new CLI works against a
server of that release.
What ran for this release: the unit and in-process tests, with the file
commands and the local admin's page run against the real control plane in
one process; the Postgres conformance and acceptance job, the end-to-end
suite on OpenSandbox's Docker runtime, the Compose start and the container
image builds, in CI on each pull request (#158, #159, #160) and on this
release's preparation. The commands were also run by hand against a
dev-mode server, and the page in a browser against a demo-mode server.
What has not run: `diff` and `apply` against a real provider's pool, a
server on Postgres or a server with a secrets key; two people applying
different files at once; the local admin on Linux or Windows; and
everything listed as not run under 0.1.0-alpha.8, which this release does
not change.
Upgrading from 0.1.0-alpha.8: no migration, configuration or API change.

### Added

- `differently diff` and `differently apply`: an installation's setup in a
  file in the repository ([guide](docs/guides/setup-file.md)).
  `differently.yaml` holds the pools work may run on (the same shape as the
  server config file's `pools`), the global placement policy and the
  templates. `diff` prints what differs and changes nothing; `apply` makes
  the server match through the admin API, and applying the same file again
  changes nothing. A field the file leaves out stays as the server has it,
  and a pool or template the file does not name is left alone unless
  `--prune` is given. A pool's attestations, a template's images and the
  policy are exact when the file gives them, because each decides where
  work may run. `apply` changes nothing when the file asks for what the API
  cannot do (an existing pool's adapter, trust, labels or config, or
  anything the server's own config file declares). The calls are made in
  order and are not one transaction: a refusal part-way leaves the earlier
  ones, and applying again goes on. `diff --exit-code` and `-o json` are
  for CI. Credentials are never in the file. Tested against the real
  control plane in one process and by hand against a dev-mode server; not
  against a real provider's pool or a server on Postgres.
- The setup file also holds `organizations`, each with its `quota`, its
  placement `policy` and its `projects`, which have the same two
  ([guide](docs/guides/setup-file.md#organizations-and-projects)). The file
  has no IDs: an organization is found by name and a project by name within
  it. One that is missing is created, with its projects and policies in the
  same apply; none is ever deleted, renamed or suspended from the file,
  with or without `--prune`. A quota and a scoped policy are whole when the
  file gives them and not compared when it does not. A name the server has
  twice cannot be applied. A key the file writes in another case
  (`maxconcurrency`) is read as the same key, as the parser and the server
  read it. API keys, stored secrets and watched stacks are not in the file.
- `differently console` shows the setup file: the file beside the command
  (or `-f`) compared with the orchestrator, as `differently diff` prints it,
  and an Apply button that does what `differently apply` does. The button
  never deletes, applies nothing while something in the file cannot be
  applied, and applies only the plan the page showed: if the file or the
  server changed since, it is refused. The endpoint behind it is the first
  of the local admin's own that changes anything, so beyond the run's
  session it takes only a JSON body, which a form on another site cannot
  send. Tested against the real control plane in one process and in a
  browser against a demo-mode server.

## [0.1.0-alpha.8] — 2026-11-27

Eighth alpha, published as a GitHub pre-release. Not for production. Its
subject is adoption: less to deploy before anything works.
Differently no longer needs a database. The store is a driver; `file` and
`sqlite` keep the records on one machine, a config that names no store gets
`file`, and the Compose stack runs without Postgres. Postgres remains the
store for several replicas.
Managing no longer needs a deployed admin app: `differently console` serves
the admin page from the CLI on your machine, and `differently discover` reads
what your cloud tools can reach and says what could run there.
Also here: `differently-server --demo`, the sandbox acid test, and the GKE
work on the experimental `agent-sandbox` adapter.
What ran for this release: the unit and in-process tests, the store
conformance suite on every driver, the server acceptance scenarios on the
memory, file, SQLite and Postgres stores, the end-to-end suite on
OpenSandbox's Docker runtime, the Compose start and the container image
builds, in CI on each pull request and on this release's preparation. The
file and SQLite stores each kept every acknowledged write when the process
was killed, in tests and with a real server on macOS. The Compose stack on
the file store was started from the image built from this release's
preparation; the published image is checked by CI once the tag exists.
What has not run: a power cut or a full disk under the file or SQLite store,
either store on a network filesystem or under load, `differently discover`
against a real Kubernetes or GKE cluster, `differently console` on Linux or
Windows or against a server over HTTPS, the GKE features of `agent-sandbox`
on GKE, and everything listed as not run under 0.1.0-alpha.7.
Upgrading from 0.1.0-alpha.7:
- **A config file with no `store` section** now keeps its state in files
  under `dataDir` and will not start if it cannot write there. Say
  `store: {driver: memory}` to keep the old behaviour.
- **A Compose stack from an earlier file** has its records in Postgres, and
  the new file has none. Keep your `compose.yaml` and change only
  `DIFFERENTLY_VERSION`, or start again with the new file
  ([From a stack with Postgres](docs/deploy/docker.md#from-a-stack-with-postgres)).
  No tool copies records between stores yet.
- Installations on Postgres and Helm installs: no migration, configuration
  or API change.

### Added

- A store on SQLite: `store: {driver: sqlite}` keeps Differently's records
  in one database file, `<dataDir>/sqlite/differently.db`, with no database
  service ([the sqlite driver](docs/adapters/stores.md#the-sqlite-driver)).
  It is the postgres driver's queries and tables in SQLite's dialect; every
  write is one transaction and one runs at a time, commits are synced, and a
  second server on the same file is refused. The file can be read with
  `sqlite3` while the server runs. It supports one replica. It is built on
  `modernc.org/sqlite`, which is Go with no C library, and adds about 4 MB
  to `differently-server` (14.9 to 18.6 MB stripped on macOS arm64). Tested
  with the conformance suite, the server acceptance scenarios
  (`make test-stores`), a process killed while writing, and a real server
  killed and restarted on macOS. The Helm chart does not offer it yet.
- A store that needs no database: `store: {driver: file}` keeps
  Differently's records in files under `<dataDir>/store`
  ([the file driver](docs/adapters/stores.md#the-file-driver)). The rules
  are the memory store's own code; the driver records each change it makes
  and writes it to a journal that is synced before the call returns, with
  the audit chain in an append-only file of its own and a snapshot that the
  journal is folded into. A server killed outright keeps everything it
  reported as done; a write cut short is cut off at start; a damaged file is
  refused; a failed write to disk stops the store from answering; a second
  server on the same directory is refused. It supports one replica and holds
  all state in memory as well. `memory` is still the default when the config
  names no store, and the Helm chart does not offer `file` yet. Tested with
  the conformance suite (the directory reopened and compared after every
  test), the server acceptance scenarios (`make test-stores`, now part of
  `make verify`), a process killed while writing, and a real server killed
  and restarted on macOS. Not tested: a power cut or a full disk on real
  hardware, and network filesystems.
- `differently console`: the local admin, a page the CLI serves on this
  machine and opens in a browser. It separates managing from orchestrating:
  it deploys nothing, stores nothing and stops with the command. It shows
  what `differently discover` finds and, when an orchestrator
  (`differently-server`) is configured and answers, that orchestrator's
  version, pools and the built-in dashboard, reached with the key the CLI
  already uses, which the browser never holds. With no orchestrator it says
  so, and says what is then missing: routing, placement policy, quotas and
  the audit record. It listens on 127.0.0.1 only; the address it prints
  carries a token for the run, and requests from other sites, under another
  host name or without that session are refused before anything is read or
  forwarded. Only `/v1/*` and `/version` are forwarded. The dashboard, when
  served this way, asks for no key and links back to the local page. Tested
  in process against a stand-in orchestrator, and run in a browser against a
  demo-mode server: the page, the dashboard, draining a pool through it, and
  the page with the server stopped.
- `differently discover`: what the cloud tools on this machine can reach and
  what Differently could run there. It looks for `gcloud`, `kubectl`, `helm`,
  `docker`, `az` and `aws`, reports each one's version and the account,
  project or context it points at, and lists what it finds: GKE clusters in
  gcloud's current project, kubectl's contexts, OpenSandbox or agent-sandbox
  on the current context, and a running Docker daemon. From that it names
  the setups possible from here, each with the reason and the next command
  or guide. It needs no Differently server, changes nothing, and uses each
  tool's own sign-in, so Differently sees no cloud credential;
  `--show-commands` lists every command it ran and `-o json` gives the
  report to a script. A tool that is signed out or a cluster that does not
  answer is a note on its row. Azure and AWS resources are not listed yet.
  Tested with fake tools; run on one machine with Docker, gcloud (signed
  out), kubectl (no context), helm and az.
- `differently-server --demo` (`make demo`): a separate installation for
  showing placement without any real provider. Six mock providers on the
  fake adapter (two private, four external, with regions, list prices,
  illustrative attestations and monthly budgets) and generated traffic run
  through the real scheduler, policy engine, API and audit log. A presenter
  page at `/demo/` switches between situations (normal day, quarter-end
  peak, regulated workload, EU data residency, vendor incident), each with
  what to point out, and the startup message says how to watch it on the
  console's Live routing page. Prices are multiplied by 3,600 so budgets
  fill in minutes. A test runs the demo configuration through the control
  plane in process and checks each situation's talk track
  ([quickstart](docs/guides/quickstart.md#watch-placement-with-pretend-providers)).
- The sandbox acid test, levels 0–2 ([docs/acid-test.md](docs/acid-test.md)):
  `internal/acid` checks any adapter against the contract (level 0),
  commands (level 1) and files (level 2), each test answering pass,
  unsupported, fail or dishonest. `differently-acid run` runs it against a
  pool from a config file and writes a JSON result; `differently-acid
  report` prints results side by side. `go test` runs it against devhost,
  the fake adapter, a `remote` pool served by `adapterhttp.Handler`, and the
  Daytona adapter's fake API. Run live against OpenSandbox's Docker runtime
  on Colima, where it found the first fix below.
- `agent-sandbox` adapter (experimental): `auth: google` authenticates to a
  GKE cluster with a Google credential (the VM's service account through the
  metadata server, a key, or workload identity federation) instead of a
  Kubernetes token, so a control plane on Compute Engine can drive GKE pools.
  Tokens carry the `userinfo.email` scope GKE needs for RBAC; the API server
  must be `https://`; federation must impersonate a service account; a token
  the API server rejects is dropped (at most every 10 seconds). The Compute Engine guide gives the
  control node that scope. Google credentials now take several scopes.
  Tested with fakes; not run against GKE.
- `agent-sandbox` adapter (experimental): pause/resume on a warm pool with
  GKE Pod Snapshots. A pool with both `warmPool` and `podSnapshotPolicy`
  claims a running warm pod and gives it a snapshot group of its own through
  the claim's `additionalPodMetadata`, so fast starts and checkpointing
  pauses combine; snapshots and fork are not offered there. Claims are
  polled every 100 ms, so a create from a warm pool took 110 ms on kind
  (was 510 ms). Needs `differently.dev` in agent-sandbox's
  `allowed-label-domains`. Run against agent-sandbox v1.0.12 on kind with a
  stand-in for GKE's snapshot controller; not run on GKE.
- `gcp-sandboxes` adapter (experimental): a live test against a real Agent
  Platform engine (`TestLiveGCPSandboxes`, build tags
  `live,experimental_adapters`). It covers what Differently relies on, and
  reports whether processes survive `:pause` and a snapshot, which Google
  does not document. It has not been run.


- `docs/deploy/gcp-vms.md`: the verified Azure VMs layout (k3s, OpenSandbox
  with Fast Sandbox on nested KVM, managed Postgres, a snapshot registry and a
  secret store) translated to two Compute Engine VMs with Cloud SQL, Artifact
  Registry and Secret Manager. Documented, not run: every `gcloud` flag was
  checked against the SDK's help, and nothing was created on Google Cloud.
- `docs/deploy/day-2.md`, [move an installation to another cloud](docs/deploy/day-2.md#move-an-installation-to-another-cloud):
  what moves with the database and what does not, why two control planes
  must never run from copies of the same data (each reconciler deletes the
  sandboxes the other created on shared providers), draining private pools
  first or cutting over in one window, the window's steps, and rollback.
  Documented, not run.
- `agent-sandbox` adapter (experimental): snapshots, fork and pause/resume on
  GKE through [GKE Pod Snapshots](docs/providers/agent-sandbox.md#snapshots-fork-and-pauseresume-on-gke)
  of gVisor pods, with `config.podSnapshotPolicy`. A snapshot captures the
  pod's memory, processes and root filesystem. A pause checkpoints the
  sandbox and deletes its pod, so a paused sandbox holds no slot. The pool is
  unhealthy unless the PodSnapshotPolicy groups snapshots by a per-sandbox
  label, because GKE otherwise restores any new pod with a matching spec from
  the newest snapshot, possibly another tenant's; a fork leaves its source's
  group once restored, and must be asked for at its source's size. A fork or
  resume that GKE started fresh instead of restoring is detected through a
  marker file per checkpoint, and fails rather than running on without its
  state; three such resumes fail the sandbox. Stop/start is not offered with
  snapshots. Tested with a fake server;
  `TestLivePodSnapshots` is written but has not run on GKE.

### Changed

- **The Compose stack has no Postgres.** `deploy/compose/compose.yaml` runs
  two containers, OpenSandbox and Differently, and Differently keeps its
  records with the file store in a volume, `differently-data`. `.env` has
  three secrets, not four: `POSTGRES_PASSWORD` is gone. Back up by stopping
  the server and copying `/var/lib/differently` out of its container
  ([guide](docs/deploy/docker.md#keep-it-running)). A stack installed from
  an earlier file keeps its records in Postgres and is not converted: see
  the upgrade note above. `test/compose/check.sh` now also checks that no
  other service runs, that the server is on the file store, that the
  installation and the audit chain are the same after the containers are
  recreated, and that the guide's backup gives a copy of the records.

- **A config file that names no store now keeps its state.** It gets the
  `file` store, under `dataDir` (`/var/lib/differently` unless set), where it
  used to get `memory` and lose everything at a restart. What changes for an
  existing installation with no `store` section: the server writes to its
  data directory, and refuses to start if it cannot, with an error that
  names the directory and the ways out (`dataDir`, `--data-dir`, or another
  `store.driver`). To keep the old behaviour, say `store: {driver: memory}`.
  Unchanged: `differently-server --dev` with no config file (memory), the
  Helm chart (it sets `store.driver`, `memory` by default) and the Compose
  stack (Postgres). `differently-server preflight` no longer opens a store
  that lives in the data directory, which a running server holds; it checks
  that the directory can be written. The dev-mode welcome says where the
  records are kept when they are kept. The server image now has
  `/var/lib/differently`, owned by the server's user, so the default store
  works in a container; mount a volume there to keep it when the container
  is replaced.

- The store is chosen through a registry of drivers, not a fixed pair. A
  driver registers under a name (`store.Register`), `store.driver` names
  one, and the server opens it without knowing what is behind it; no query
  language is part of the contract, which is the `store.Store` interface and
  the conformance suite `storetest.Run`
  ([store drivers](docs/adapters/stores.md)). The default build still holds
  `memory` and `postgres` and behaves as before, with three differences: a
  name the build lacks is refused with the names it has (it was "must be
  memory or postgres"), a server on a store that does not survive a restart
  says so at start outside dev mode, and `differently-server migrate` and
  the preflight check ask the driver what it needs instead of testing for
  Postgres. No new driver is added here: durable state still needs Postgres.

- The provider comparison at `/compare/` has 29 entries and three corrected
  prices, read on 18 November 2026.
  - **gke-sandboxes** is added: Energy's open-source setup for running
    sandboxes on your own GKE cluster. It has no list price. Its authors'
    estimate ($0.019 for each hour a sandbox is awake, a whole cluster bill
    shared by 520 mostly idle sandboxes) is quoted beside the entry with its
    source and kept off the price scale. Differently has no adapter for it.
  - **Modal** is now shown as billed on use, $0.066 to $0.119 an hour: it
    charges the larger of what a sandbox reserves and what it uses, and
    reserves 0.125 core unless told otherwise. It was shown at $0.119 only.
  - **Fly.io Machines** has a figure, $0.019 to $0.046 an hour, from a
    `shared-cpu-2x` to a `performance-1x` Machine with 2 GB. It was "not
    comparable".
  - **Sprites** uses the CPU rate Fly states, $0.0385 an hour, not the
    $0.03825 its worked example implies.

  The console's catalog and the simulator read the same file, so they change
  with it. The share image was redrawn for 29.

### Fixed

- `differently-server` takes its ports before it starts the scheduler or
  prints that it is running. A second server on a port already in use, such
  as a dev or demo server started while another runs, printed the full
  welcome and only then failed with `address already in use`; it now stops
  first, naming the address and saying to stop the other server or pass
  `--listen` (or change `metrics.listen` for the metrics port).
- `differently-server --dev --config FILE` accepts a file with `devhost`
  pools without `dev: true` in it: the flag is now applied before the file
  is validated, not after, so the validator no longer refused a devhost pool
  the flag allowed. Without `--dev` or `dev: true` such a file is still
  refused, by `serve`, `migrate` and `preflight` alike.
- A drained pool looks drained, and the same, in the built-in dashboard and
  the console. After `pool use` or `pool drain`, the dashboard's Overview
  still called the other pools healthy and the console's Home called them
  disabled. Both now show a State column (enabled, draining or disabled)
  beside Health, since a drained pool can still be healthy. `GET
  /v1/capabilities` gains `draining`, true for an enabled pool that is
  drained; `enabled` still means new sandboxes may go there, so both false
  means disabled. The SDK types and the OpenAPI file describe it.
- `gcp-sandboxes`, `agentcore` and `northflank` (experimental): file reads
  go through commands in 512 KiB pieces instead of one answer holding the
  whole file, so a file over about 750 KB no longer exceeds the roughly 1 MB
  a command's answer may carry on Agent Platform. A small file still takes
  one command, and a file that changes while it is read is refused rather
  than spliced. Tested with a local shell; not run against the backends.
- `gcp-sandboxes`: a fork from a snapshot was refused, because snapshots
  were taken with Google's default owner while forks are created with the
  installation as owner; a snapshot now takes its source's owner. The
  adapter no longer sets a Google `ttl`, which can never move: extending a
  sandbox's TTL left Google to delete it at the original deadline, and a
  sandbox without a TTL was deleted after 7 days. A request's missing
  template or snapshot, and a slow create, now fail that one sandbox instead
  of marking the pool unhealthy. Tested against the fake server only.
- `opensandbox` adapter: a container the Docker runtime cannot start no
  longer counts against the pool's health. A request Docker refuses (more
  CPUs than the host has) fails the sandbox as `invalid_request`; any other
  start failure is retried as `sandbox_failed`. Both were
  `provider_unavailable`, which marks the whole pool unhealthy.
- `remote` pools: a plugin that rejects the adapter token now reads as
  `provider_unavailable`, the pool's credential problem, as for every other
  backend. It was passed through as `unauthenticated`, which reached API
  callers as a 401 about their own key.
- `daytona` adapter: pausing a container-class sandbox answers
  `unsupported_operation` (the feature is not declared for containers)
  instead of passing Daytona's 422 on as `invalid_request`.
- `gcp-sandboxes` adapter (experimental): deleting a sandbox that is already
  being deleted succeeds, whether Google answers `NOT_FOUND` or
  `FAILED_PRECONDITION`.

## [0.1.0-alpha.7] — 2026-11-19

Seventh alpha, published as a GitHub pre-release. Not for production. A small
one: an experimental adapter for Groundbox, and the feature-parity page gains
the row for setting a template on a running server. Nothing in the default
build changed since 0.1.0-alpha.6: the Groundbox adapter is behind the
`experimental_adapters` build tag, like every adapter outside the default
set, so the published binaries and images behave as 0.1.0-alpha.6 did apart
from their version.
What ran for this release: the unit and in-process tests, the Postgres
conformance and acceptance job, the end-to-end suite on OpenSandbox's Docker
runtime, the Compose start and the container image builds, in CI on each
pull request (#117, #126) and on this release's preparation. The Groundbox
adapter's live test was run against Groundbox's hosted API on 2026-11-18 by
a Groundbox maintainer, who wrote the adapter.
What has not run: the Groundbox adapter by the Differently maintainers,
against Groundbox or through a Differently server; and everything listed as
not run under 0.1.0-alpha.6, which this release does not change.
Upgrading from 0.1.0-alpha.6: no migration, configuration or API change.

### Added

- `groundbox` adapter for [Groundbox](docs/providers/groundbox.md), a hosted
  sandbox service (Firecracker microVMs), always external and experimental
  (`experimental_adapters` build tag): exec, streamed exec and stdin over
  Groundbox's WebSocket endpoint, files, stop/start keeping the disk,
  pause/resume, Groundbox's own idle pause with wake on request (the adapter
  is an `adapter.NativeIdler`), memory snapshots that outlive their sandbox
  and fork from them, sandboxes from a template or a Docker image, port URLs
  (share links or public), egress allow and deny lists, and the auto-stop
  time as the TTL backstop. Tested with a fake
  server, and run against Groundbox's live API and through a Differently
  server on 2026-11-18 by a Groundbox maintainer; the Differently maintainers
  have not run it. It is on the comparison page with its list price.

### Changed (documentation)

- `docs/feature-parity.md` has a row for one template name across providers,
  set in the config file or on a running server, with what has not run: no
  real provider and no two server processes on one database.

## [0.1.0-alpha.6] — 2026-11-18

Sixth alpha, published as a GitHub pre-release. Not for production. This one
is about the first hour with Differently: getting it, running a first
sandbox, and getting straight answers before committing to it. Installing is
one command and a first sandbox is one more (`differently run`); the SDKs
find a local server by themselves; a real installation gives a first sandbox
with no ID copied by hand; the whole stack starts on a Docker host from one
downloaded Compose file and published images; one template name covers each
provider's own image and can be set on a running server; and the website
gains an explainer, a page of questions people ask, `/agents.txt` and
`/llms.txt`. The guides were also made to agree on what has been verified.

What ran for this release: the unit and in-process tests, the Postgres
conformance and acceptance job, the end-to-end suite on OpenSandbox's Docker
runtime and the container image builds, in CI on each pull request (#115 to
#123). From #120 on, CI also starts the new Compose file on a runner and
runs one sandbox through it, with the server image built from the commit
and with the published `0.1.0-alpha.5` image. The merged tree passed
`make verify`, `make test-postgres` against a local PostgreSQL and the site
build before this release was prepared. By hand: the three commands with an
empty home directory, from a release of the branch served locally, and both
SDK snippets with nothing configured; `login`, `admin org create` and `run`
against a server started from a config file without `--dev`, with a `remote`
plugin as its pool; the template commands against a dev-mode server with
three pools, one process throughout; and the guides' laptop examples as
written.

What has not run: `install.sh` against a GitHub release before this one was
published; the Compose file anywhere but GitHub's Linux runner (not Docker
Desktop, Colima, rootless Docker, Podman or arm64), and anything in its
guide after the first sandbox; templates and the no-copied-ID sequence
against a real sandbox backend or a cluster, and stored templates with two
server processes on one database; the Helm chart on a cluster; the SDKs'
local-server fallback on Windows, Deno, Bun or Node below 20.16; and the
live adapter tests against Daytona and Freestyle accounts and the Kubernetes
and Fast Sandbox runtimes, which last ran on earlier code (see `Verified`
under 0.1.0-alpha.2).

Upgrading from 0.1.0-alpha.5: the Postgres store gains migration
`0006_templates` (one new table), applied by `differently-server migrate` as
the chart already runs it; like every migration it is forward only. A server
older than this release does not know templates set through the API, so set
them once every replica runs this release, and move them into the config
file before rolling back. In the CLI, `differently capabilities` and
`differently admin org create` print a table and need `-o json` for the old
output; `differently key create` with neither `--org` nor `--key-project`
limits a key that holds only `sandboxes:` scopes to the default project
(`--org` gives the old result); and a saved project is used only with the
server it was saved for. In the API, a refusal with `no_eligible_pool` can
carry a more specific reason and a `template` or `pool` detail under the
same code; a sandbox whose template is removed before it boots fails instead
of booting the plain name; `POST /v1/sandboxes` refuses control characters
in `template`; `DELETE /v1/admin/pools/{name}` answers 409 while the pool is
the only one a stored template can run on; and items of `GET /v1/templates`
gain `source`. The audit log gains the actions `template.put`,
`template.image_delete`, `template.delete` and `sandbox.placed_again`.

### Added

- **A template can be set on a running server**, with no config edit and no
  restart. Until now templates lived only in the server's config file.
  - `differently admin template set python --image POOL=IMAGE ...` gives a
    name an image on each pool named, creating the template if needed.
    Running it again with one `--image` adds a provider or points one at a
    new baseline; the other pools keep theirs.
    `differently admin template remove python --pool POOL` stops offering it
    on one pool, and without `--pool` removes the template.
    `differently templates` gains a `SET BY` column: `command` or
    `config file`.
  - API, operator keys only: `PUT /v1/admin/templates/{name}` (merges: every
    image named is added or replaced, a field left out stays),
    `DELETE /v1/admin/templates/{name}` and
    `DELETE /v1/admin/templates/{name}/images/{pool}`. `GET /v1/templates`
    lists both kinds, each with `source` (`config` or `api`). Both SDKs gain
    `admin.templates.set`, `removeImage` / `remove_image` and `delete`, and
    the Go client `SetTemplate`, `RemoveTemplateImage`, `DeleteTemplate` and
    `ListTemplates`.
  - **The config file wins** a name both define: the API refuses to change
    or remove a template the file declares (409, saying so), and a stored
    template of that name is ignored, with a warning at start. Removing the
    name through the API clears that stored copy and leaves the file's in
    force.
  - A template set this way is held to the config file's rules. An image
    for a pool that does not exist is refused with the pool named, and
    control characters in an image or a description are refused as invalid.
    A template's last image on a pool that exists cannot be removed on its
    own, since with none the name would be passed to every pool as given;
    removing the template does that explicitly.
  - Deleting a pool (`DELETE /v1/admin/pools/{name}`) removes it from the
    stored templates that name it, so a pool created later under the same
    name inherits no image. The deletion is refused (409) while the pool is
    the only one a stored template can run on.
  - Stored templates are read from the database at each placement, as
    placement policies are, so a change needs no restart and no refresh: a
    replica uses it at its next decision. This was tested with a second
    scheduler on the same store, on the memory store and on Postgres; two
    server processes against one database were not run. If a template
    cannot be read, sandboxes that ask for it wait instead of having the
    name passed to a backend as given.
  - A sandbox never falls back from a template to the plain name. If the
    template is removed after the sandbox was admitted or placed, the
    sandbox fails with "template <name> was removed after this sandbox was
    requested"; if only its pool's image is removed between placement and
    provisioning, it is placed again (`sandbox.placed_again` in the audit
    log).
  - `POST /v1/sandboxes` refuses a `template` with control characters
    (`invalid_request`), on both stores.
  - **Upgrading and rolling back.** A server older than this release does
    not know stored templates: during a rolling upgrade, or after a
    rollback, it passes the name to the backend as given, on any pool the
    placement policy permits. Set templates through the API once every
    replica runs this release, and move them into the config file before
    rolling back.
  - Changes are audited as `template.put`, `template.image_delete` and
    `template.delete`, and appear in the trust report's recent admin
    actions.
  - Postgres gains the `templates` table (migration `0006_templates.sql`,
    applied at start).

- The answer to "don't I need my snapshot on every provider?", in the
  product and in the docs. Each backend boots its own images, so the
  baseline has to exist on each provider; a template gives those baselines
  one name (`templates[].images`, which existed but was only described in
  the OpenWork guide).
  - **`differently templates`** shows each template and what every pool
    boots for it, with a dash where a pool has none.
  - **`differently capabilities`** now puts the pools side by side, one
    feature per row, so what a provider cannot do is a dash next to the
    others' yes. `-o json` prints the API response as before.
  - **`--from-snapshot`** on `differently sandbox create` and
    `differently run` starts a sandbox from a snapshot. The API and the SDKs
    already could.
  - **Refusals say what is missing.** A request for a template that no
    permitted pool has fails with "no permitted pool has template <name>"
    (detail `template`), and a restore or fork that the snapshot's pool
    cannot take names that pool (detail `pool`). Both keep the code
    `no_eligible_pool`; before, both said only that no pool satisfied the
    policy.
  - [One baseline on every provider](docs/guides/baselines.md): what is
    shared across providers (the name) and what is not (the image, a running
    sandbox, a snapshot), the three steps, and a two-pool example that runs
    in dev mode.
  - [Questions people ask](docs/faq.md): short answers on snapshots,
    switching providers, outages, trust and readiness, each saying where
    Differently stops. The landing page shows six of them.

- A first sandbox takes three commands and no toolchain, account, cluster or
  database: install, `differently-server --dev`, `differently run -- echo hello`.
  - **`install.sh`**, served at
    `https://different-ai.github.io/differently/install.sh`. It downloads the
    release archive for the machine (macOS or Linux, amd64 or arm64), checks
    it against the release's `checksums.txt`, and puts `differently` and
    `differently-server` in `~/.local/bin` without `sudo`.
    `DIFFERENTLY_VERSION`, `DIFFERENTLY_INSTALL_DIR` and
    `DIFFERENTLY_DOWNLOAD_URL` (for a mirror) change what it installs, where
    to, and where from. `test/install` runs it against a release served
    locally; it has not been run against the GitHub release itself.
  - **`differently run -- COMMAND`** creates a sandbox, waits for it, runs
    the command with its output streamed, deletes the sandbox and exits with
    the command's code. `--keep` leaves the sandbox. It is deleted on a
    failure or an interrupt too.
  - **The SDKs find a local dev server by themselves**, as the CLI already
    did. With no key set and a URL on this machine, the TypeScript and Python
    clients read `~/.differently/dev/token` and use `prj_default`, so
    `new Differently()` and `sandboxes.create()` need no arguments. The token
    is never read for another host. Both gain a default project
    (`projectId` / `project_id`, or `DIFFERENTLY_PROJECT`) for organization
    and operator keys.
  - Dev mode prints its address, the token's path and the next command to
    type, and the CLI says how to start a server when nothing answers on
    this machine.
- On a real installation a first sandbox takes three commands after reading
  the bootstrap operator token, and no ID is copied from one into the next:
  `differently login`, `differently admin org create NAME`,
  `differently run -- echo hello`. Only the CLI changed: organization and
  operator keys must still name a project on every create, and the server
  creates no tenant by itself.
  - **`differently admin org create NAME`** prints the IDs of the
    organization and its first project in a short table instead of raw JSON
    (`-o json` prints the response as before). When the CLI has no default
    project (none saved, no `--project`, no `DIFFERENTLY_PROJECT`, no local
    dev server), it saves the new one as the default and says so. It never
    replaces a saved project, and it does not write into a config saved for
    another server or into one it cannot parse.
  - **A saved project belongs to one server.** The CLI uses it only with the
    server it was saved for (the URL `login` saved, or the one
    `admin org create` ran against), so it is never sent to another
    installation and never hides a local dev server's `prj_default`. Saving
    a project does not change which server the CLI talks to, and a key from
    the environment is never written.
  - **`differently login`** with a key that is not limited to one project
    saves the only project the key can see. With none it says which command
    makes one; with several it lists them and saves none
    (`differently login --project ID` saves a chosen one). A project saved
    before is kept only while the key can still see it, and the dev
    server's `prj_default` is no longer saved when logging in to another
    server on the same machine.
  - **`differently key create NAME`** without `--org` and `--key-project`
    limits a key that holds only `sandboxes:` scopes (the default) to the
    default project and looks up its organization, so
    `differently key create dev` works after the commands above. A key with
    any other scope (`projects:write`, `keys:write`, `org:admin`, `admin`,
    ...) is not narrowed, since the server refuses a project-limited key to
    create or delete projects; `--key-project` limits it. `--key-project`
    alone looks up the organization too, and `--org` alone still makes a
    key for the whole organization. The output says where the new key
    works, and when that is the default project.
  - A create refused because no project was named now says how to get a
    default project.
  - The Helm chart's notes, the [Kubernetes](docs/deploy/kubernetes.md) and
    [single-VM](docs/deploy/single-vm.md) guides and
    [organization onboarding](docs/guides/organization-onboarding.md) show
    this sequence instead of `curl` with `jq` or ID placeholders.

  Run by hand against a server started from a config file without `--dev`
  (memory store, one `remote` pool); not run on a cluster.
- Entry points for people and for agents.
  - [Differently explained](docs/explainer.md): what it is in plain words,
    and what a newcomer can ignore until later.
  - [Use Differently with a coding agent](docs/guides/agents.md): a prompt to
    paste, and tasks written for the agent with a check after each step. The
    website serves it as `/agents.txt`.
  - The website serves `/llms.txt`, an index of the documentation, and every
    docs page as Markdown at its address plus `index.md`. A link in them to a
    page the site does not have fails the build.
  - The README, the quickstart and the landing page open with the same three
    commands; the landing page no longer opens with `helm install`.

- The real stack on any Docker host takes one downloaded file and no clone,
  Go or build: [`deploy/compose/compose.yaml`](deploy/compose/compose.yaml),
  served at `https://different-ai.github.io/differently/compose.yaml`, and
  the guide [One Docker host](docs/deploy/docker.md).
  - It runs Postgres 17 with a named volume, OpenSandbox 1.2.0 with the
    Docker runtime and the published `differently-server` image, whose
    version is one variable (`DIFFERENTLY_VERSION`). Both config files are
    inside it, which needs Docker Compose 2.23.1 or newer.
  - **No credentials ship in the file.** The operator token, the secrets
    key, the database password and the OpenSandbox key come from a `.env`
    file that six documented lines create from the image itself
    (`differently-server token` and `secrets-key`). Without it
    `docker compose` refuses to start and says so.
  - **Less is published by default.** The API is
    published on `127.0.0.1`; Postgres, the OpenSandbox API and `/metrics`
    are not published; sandbox control ports, which have no authentication
    of their own, are published on Docker's bridge gateway only
    (`publish_host`), not on every interface as OpenSandbox does by
    default. Whether another machine can route to the gateway address
    depends on the host's forwarding and firewall, which is untested.
  - The server image's own CLI runs the first sandbox
    (`docker compose exec server differently ...`), so nothing is installed.
  - CI starts the file as the guide says on every pull request and creates,
    uses and deletes one sandbox (`test/compose/check.sh`, the
    `docker host stack` jobs): with the server image built from the pull
    request, and with the published image the file names. Not run on Docker
    Desktop, Colima, rootless Docker, Podman or arm64. `test/e2e` is unchanged and
    still builds from the checkout.

- The load simulator at `/simulator/` shows how routing is set up and lets
  the visitor configure more of it.
  - **Priority.** A Policy tab walks through who picks the provider, the rule
    (strategy and external gate) and the priority for the next sandbox. That
    list is the placement policy's own ranking, asked several times a second
    for one more sandbox, with the policy's reason for each provider it holds
    back; badges on the provider cards match it, and a fold-out shows the
    configuration that produces it.
  - **Quotas.** The tenant's `maxActiveSandboxes` and `maxQueued`, set
    through the admin API: over the first a sandbox stays queued, over the
    second a create is refused.
  - **Audit.** The page can show every audit entry with its sequence number
    and hash, and asks the control plane to verify the chain. The words
    policy, quotas and audit in the diagram open these tabs.
  - **Providers.** Any provider of the comparison can be added while the
    simulation runs, and each can be removed. Adding one says nothing about
    whether Differently has an adapter for it: every pool is the fake
    adapter.
  - **Lifecycle.** Starts and lengths are random, and a run begins empty. A
    chosen share of sandboxes is kept after its session: it hibernates when
    idle (a pause, a snapshot where the pool takes one), is woken by its
    client's next session, and is deleted by `maxPausedSeconds`. What a
    snapshot, a wake and a cold start take is set on the page.
  - **Timeline.** A run lasts one, four or eight simulated hours or has no
    limit; the bar shows the simulated time, the progress and what has been
    spent at list price (running time only: storage for hibernated
    sandboxes, minimums and plans are not counted).

  The sidebar is a scenario pick list and the load. `internal/loadsim` gains
  `AddProvider`, `SetQuota`, `VerifyAudit`, a keep share in the load and the
  policy's ranking in each snapshot. The WebAssembly build is about 5 MB
  compressed.

### Changed

- `differently capabilities` prints a table by default. Scripts that read
  its JSON need `-o json`.
- `differently admin org create` prints a table by default. Scripts that
  read its JSON need `-o json`.
- `differently key create` without `--org` and `--key-project` limits a
  key that holds only `sandboxes:` scopes to the CLI's default project when
  there is one. An organization key with a default project used to get an
  organization-wide key; pass `--org` for that. A key with any other scope
  is made as before.
- A project saved by `differently login` is used only with the URL that
  login saved. With `--url` or `DIFFERENTLY_URL` pointing somewhere else it
  is no longer sent.
- `docs/storage-and-lifecycle.md` said the `templates` list was
  informational. It routes: a template with `images` is placed only on the
  pools it maps.

### Fixed (documentation)

- The guides no longer contradict each other about what has been verified.
  Several pages still said that only OpenSandbox's Docker runtime had run
  with Differently, or that the Helm chart had never been installed on a
  cluster, while others recorded the Kubernetes and Fast Sandbox runs of
  2026-10-28 and 29. They now say the same thing: all three runtimes have
  run; the Kubernetes and Fast Sandbox runs and the installs on a cluster
  have not been repeated since 2026-10-29, and no published release after
  0.1.0-alpha.1 is recorded as installed on a cluster; and isolation inside
  a microVM has not been probed.
- End-to-end counts say what they count. "14/14" was every test the suite
  had on 2026-10-29. The suite has grown since, and CI runs it on the Docker
  runtime on every pull request; `test/e2e/README.md` keeps the current
  count.
- Corrected values: the default OpenSandbox URL points at namespace
  `opensandbox-system`, not `opensandbox`; the chart's NetworkPolicy allows
  OpenSandbox on port 80, so a standalone server on 8090 needs
  `networkPolicy.server.egress.opensandbox.port` set; the adapter was checked
  with `execd` `release-1.2.0` and `v1.1.0`; and a checkout's chart is
  version 0.3.0 while a release packages it as `differently-<version>.tgz`.
  The comment in `values.yaml` lists the config keys the chart really writes
  and refuses.

## [0.1.0-alpha.5] — 2026-11-17

Fifth alpha, published as a GitHub pre-release. Not for production. It starts
making Differently the place to see a whole deployment, not only its
sandboxes: it can watch the services around them (an OpenWork installation's
Den, Gateway, Workbot and runner have their health routes built in), and the
Helm chart can run the admin console with sign-in. The console also manages
each pool's prices, budget and attestations, the experimental AWS and Google
Cloud adapters take their credentials from the platform, and the website
gains a provider comparison and a load simulator.

What ran for this release: the unit and in-process tests, the Postgres
conformance and acceptance job, the end-to-end suite on OpenSandbox's Docker
runtime and the container image builds (now including the console image), in
CI on each pull request (#98 to #109). Stack health was also run by hand
against a local server with a stand-in for OpenWork's health routes, and the
console's server was run from its image's layout against a local server.

What has not run: stack probes against a live OpenWork installation; the
chart with `console.enabled` on a cluster; the live adapter tests against
Daytona and Freestyle accounts and the Kubernetes and Fast Sandbox runtimes,
which last ran on earlier code (see `Verified` under 0.1.0-alpha.2); and the
AWS and Google Cloud credential sources against those clouds.

Upgrading from 0.1.0-alpha.4: the Postgres store gains migration
`0005_stacks` (one new table), applied by `differently-server migrate` as the
chart already runs it; like every migration it is forward only. Nothing else
has to change. The audit log gains the actions `stack.put`, `stack.delete`
and `stack.health`, and `/metrics` gains `differently_stack_component_up`.
The console in the chart is off unless `console.enabled` is set, and this is
the first release with a `differently-console` image.

### Added

- The Helm chart can run the admin console with sign-in. `console.enabled`
  with `console.url` and `console.allowedEmails` adds one console pod, a
  volume for its accounts, a generated session secret kept across upgrades, a
  Service, an Ingress for the console's host and a NetworkPolicy that lets
  the pod reach only DNS and the Differently server. The console calls
  Differently inside the cluster with the bootstrap operator token, or with a
  key from `console.apiKey.existingSecret`. A new image,
  `ghcr.io/different-ai/differently-console` (`build/console.Dockerfile`), is
  built in CI and published with releases. Off by default. The templates are
  linted and rendered and the console's server was run from the image's
  layout against a local Differently; the chart with the console has not yet
  been installed on a cluster.
- Differently can watch the services around the sandboxes. A *stack*
  (`PUT /v1/admin/stacks/{name}`) names a deployment's services and where
  each answers for its health; with kind `openwork`, the roles `den-api`,
  `den-web`, `gateway`, `den-gateway`, `workbot` and `headless-runner` fill in
  OpenWork's own health and readiness routes. Every replica probes each
  component about every 10 seconds and reports `healthy`, `degraded` (up but
  not ready), `unavailable` or `unknown`, with the version the service
  states and how long it took to answer. A status that holds for two probes
  is written to the audit log as `stack.health`, once, by the leader, and
  `differently_stack_component_up` exports it for alerts. The console has a
  **Stacks** page that shows each stack beside the sandbox pools, and both
  SDKs have `admin.stacks`. Probes do not follow redirects and may carry a
  bearer token from a credential reference. This only reads: Differently does
  not deploy or configure these services, and their health never affects
  placement. Tested against stand-in servers; not yet run against a live
  OpenWork installation. The Postgres store gains migration `0005_stacks`.
- The experimental AWS and Google Cloud adapters take their credentials from
  the platform, as `azure-sandboxes` already did with a federated token.
  `aws-agentcore` accepts `{"source": "web-identity"}` (IAM Roles for
  Service Accounts), `{"source": "pod-identity"}` (EKS Pod Identity) or
  `{"source": "instance-role"}` (the EC2 instance profile) and renews the
  keys itself. `gcp-sandboxes` accepts `{"type": "metadata_server"}` (GKE
  Workload Identity, Compute Engine) or a workload identity federation
  configuration that reads a token file. `gcp-sandboxes` also advertises
  `network.egress-control` when its template has internet access off, and
  then refuses a request for a template that allows it. Tested against
  fakes only; nothing ran against AWS or Google Cloud. AWS still has no
  sandbox API with stop and start, snapshots or ports
  ([AWS](docs/providers/aws-agentcore.md),
  [Google Cloud](docs/providers/gcp-sandboxes.md)).
- The console's Providers page manages what each pool charges and may spend.
  Every pool shows its prices, this month's estimated spend against its
  budget and its attestations; Manage sets the prices, a monthly budget, the
  attestations, the concurrency limit and whether the pool is enabled. The
  page carries the provider catalog from the website's comparison (list
  prices read on 16 November 2026, how each provider bills, what it documents
  and states), so a pool can take its provider's list price in one click and
  record a certification the provider states, and a provider in the default
  build can be added from the catalog with a price and a budget. Spend is
  still the estimate from the pool's prices, not an invoice; for providers
  that bill on use the list rates give an upper bound; a recorded attestation
  is the operator's declaration, which Differently does not verify. Checked
  in a browser against a local server with simulated pools (the fake
  adapter); no real provider account was involved.
- Both SDKs can set a pool's `budget`, `attestations` and `preemption` when
  updating it (`admin.pools.update`), and the Python SDK can set `budget` and
  `attestations` when creating one. The server already accepted them.

- The website has a provider comparison at `/compare/`: 27 sandbox services
  and runtimes side by side, with list prices normalised to one sandbox of
  1 vCPU and 2 GiB for an hour, isolation, state, snapshots, self-hosting,
  what each states about SOC 2, HIPAA and ISO 27001, and how far Differently
  supports each. Prices were read on 16 November 2026 from the pages the
  table links to; nothing was benchmarked and no audit report was read. The
  data is one file, `site/src/data/providers.ts`, and the page carries Open
  Graph and Twitter metadata with a share image
  (`node scripts/compare-og.mjs` in `site/` redraws it). The page opens with
  the eight places providers differ, each explained in a box with a count
  taken from the data, and has a feature grid with one mark for each provider
  and capability: documented, with a condition, not offered or not
  documented, or not collected. A mark is a reading of the provider's
  documentation, not a test. Sections arrive with a short animation that is
  off under `prefers-reduced-motion`.
- The website has a load simulator at `/simulator/`. It runs the control
  plane itself in the visitor's browser: the HTTP API, admission, the
  placement policy, the scheduler and the in-memory store, compiled to
  WebAssembly, with simulated clients. The page fills the window and is built
  around the console's live routing diagram: your apps, Differently, and five
  pools named after providers (OpenSandbox as the private cluster, Daytona,
  Freestyle, E2B and Northflank) with their logos and list prices from the
  comparison's data, a dot for every slot and a packet for every placement.
  While it runs the visitor can turn a provider on or off, change its slots
  or make its backend fail, change the strategy and the external gate, and
  switch from placement by policy to a split by percentage, where each create
  is pinned to a provider with `placement.allowedPools`. Provider and policy
  changes go through the admin API. Clients run tasks (a sandbox per task,
  deleted after) or keep one long-lived computer that pauses and resumes.
  Every pool is the fake adapter with delays and the clock is sped up (it
  stands still while the program computes), so the page shows routing and
  scheduling decisions and says nothing about a provider or about
  performance. The program is `internal/loadsim` (tested natively), built for
  the browser by `cmd/differently-loadsim`; the site build compiles it
  (3.8 MB compressed) and the `site` workflow also runs when `internal/**`,
  `pkg/**` or `go.mod` change. `make vet` vets the browser build. The landing
  page links to it from the hero and shows the diagram in a section of its
  own.

### Fixed

- Idle preemption no longer pauses a sandbox as it starts. A create records
  its request as activity, so a sandbox that had waited in the queue longer
  than the pool's `idleSeconds` counted as idle the moment it ran, and was
  the first one paused to make room for the next waiting sandbox, before its
  caller's first command. Idle time now counts from the last call or from
  when the sandbox started running, whichever is later. Found with simulated
  load on a full private pool with no overflow: 26 placements for 19 sessions
  before, 22 for 22 after.

## [0.1.0-alpha.4] — 2026-11-17

Fourth alpha, published as a GitHub pre-release. Not for production. It adds
three controls for an operator who places work on several providers:
placement can require provider attestations (a SOC 2 Type II report, a signed
BAA and the like), a pool can carry a monthly budget, and the console shows
routing as it happens and can start a batch of sandboxes on chosen pools.

What ran for this release: the unit and in-process tests, the Postgres
conformance and acceptance job and the end-to-end suite on OpenSandbox's
Docker runtime, in CI on each pull request that added these features (#92 to
#95). The console's live view and launcher were also run by hand against a
local server with simulated pools (the fake adapter).

What has not run: the live adapter tests against Daytona and Freestyle
accounts, and the Kubernetes and Fast Sandbox runtimes. They last ran on
earlier code (see `Verified` under 0.1.0-alpha.2). Neither attestations nor
budgets have been exercised against a real provider. Attestations are
declarations Differently does not verify, and a pool's spend is an estimate
from its cost model, not a provider invoice.

Upgrading from 0.1.0-alpha.3: nothing has to change, and there is no database
migration (pools and policies are stored as documents). The new fields are
all optional: `attestations`, `budget` and `spend` on pools,
`requiredAttestations` on classifications, policies and requests, and
`attestations` in `GET /v1/capabilities`. A consumer of the audit log will
see one new action, `sandbox.rejected`, for create requests that placement
refuses.

### Added

- Placement filters on provider attestations. A pool can declare what
  whoever runs it is certified for or has signed (`attestations`, by name:
  `soc2-type2`, `iso27001`, `hipaa-baa`, ...), each with an evidence
  reference and an optional `validUntil`. A classification, a policy at any
  scope or a single request lists `requiredAttestations`; the requirements
  add up and a pool that lacks one, or holds an expired one, is ruled out
  with the reason `missing attestations: ...`. Private pools are not exempt.
  With no qualifying pool the create call answers `422 no_eligible_pool`
  and names what was required. Available in the config file, the Helm
  chart, `POST`/`PATCH /v1/admin/pools`, the CLI (`pool add --attestation`,
  `sandbox create --require-attestation`), the SDK types, the placement
  explanation, `GET /v1/capabilities` (names only) and the trust report.
  Differently enforces these declarations and does not verify them.
- A monthly budget per pool (`budget: {monthly: N}`, in the cost model's
  currency). Once the pool's estimated spend for the calendar month reaches
  it, the pool takes no new sandboxes: work goes to the next ranked pool, an
  overflow policy may use an approved external pool, and work with nowhere
  else to go waits. Running sandboxes are not stopped. The estimate prices
  this month's run time with the pool's cost model; it is not a provider
  invoice, and a budget on a pool without a cost model is refused. Pools
  report `spend` (`month`, `estimated`, `budgetReached`). Available in the
  config file, the Helm chart, `POST`/`PATCH /v1/admin/pools`, the CLI
  (`pool add --cost ... --monthly-budget`, `pool budget NAME AMOUNT`), the
  SDK types and the OpenAPI document. The per-tenant `poolBudgetsPerHour`
  quota field is unchanged and still not enforced.
- A **Live routing** page in the console. It draws your apps, Differently and
  every pool the way the intro video does, from live data: sandboxes on each
  pool, placements in the last five minutes, the external gate from the
  global policy, budgets and attestations, a running decision log, and the
  sandboxes that are waiting with the reason for each. Packets move as
  sandboxes are placed, and a click on a decision shows every pool that was
  considered and why. It polls the public API every two seconds and needs a
  key that can read the audit log.
- **Launch sandboxes** from the console's Live routing page: set a count per
  pool, choose the profile, template and time to live, and create the batch.
  Each sandbox is pinned to its pool, so policy, quotas and budgets still
  apply; pools the policy does not approve cannot be chosen, and a full pool
  takes its sandboxes as slots free up. The dialog shows free slots and an
  estimated hourly cost, then what was accepted or refused and why.
- A create request that placement refuses (`422 no_eligible_pool` or
  `unsupported_capability`) is now recorded on the audit log as
  `sandbox.rejected`, with the error code, the reason, the classification
  and any required attestations. Refusals used to leave no trace.

### Tests

- The server acceptance scenarios (`internal/server`) run on Postgres as well
  as the memory store: every pull request runs them against Postgres 17 in
  the `postgres conformance and acceptance` job, and `make test-postgres`
  runs them locally. They used to run only on the memory store, which
  production does not use. The first run found no defect. A run that is meant
  to use Postgres now fails, instead of skipping, when it has no database.
- CI runs the end-to-end suite (`test/e2e`) on every pull request: Postgres,
  `differently-server` and an OpenSandbox 1.2.0 server on the Docker runtime,
  driven through the public API. It had only been run by hand, and not at all
  for 0.1.0-alpha.3; its first CI run, on that release's code, passed 16
  tests and skipped the two that need a desktop image or a microVM pool. The
  Kubernetes and Fast Sandbox runtimes are still run by hand.

## [0.1.0-alpha.3] — 2026-11-10

Third alpha, published as a GitHub pre-release. Not for production. It is
mostly a correctness release: a review of the code found ten defects in
placement, the scheduler, the reconciler and the clients, and each is fixed
with a test that fails on the old behaviour. The default build is cut to the
adapters that have run against real backends, and the release workflow now
runs the checks before it publishes.

What has not run for this release: the end-to-end suite and the live adapter
tests. They last ran on the code before these changes (see `Verified` under
0.1.0-alpha.2 and the sections below). The fixes are covered by in-process
tests and, for the store, by the Postgres conformance job in CI.

Upgrading from 0.1.0-alpha.2:

- A config file or API call that names one of the 13 experimental adapter
  kinds is refused by the published image (first section below).
- A client that lists sandboxes by status needs to add `pausing`.
- `PATCH /v1/sandboxes/{id}` with `ttlSeconds: 0` answers 400; use `DELETE`.

### Documentation and CI

- The SDK READMEs install the SDKs from this repository. Neither is
  published: `pip install differently` installs an unrelated project of that
  name, and `npm install @differently/sdk` finds nothing. Their method
  tables no longer list `admin.agents.list`, which does not exist.
- `make vet` and CI compile and vet the end-to-end and live test files
  (`-tags "e2e live"`), which no job runs, so they cannot stop compiling
  unnoticed.
- The release workflow runs gofmt, vet, the Go tests (default and
  experimental builds) and the Helm lint before it publishes binaries, the
  chart or images.
- The chart's `appVersion` names this release, so installing the chart from
  a checkout pulls an image that exists. It used to name `0.1.0`, which was
  never published; the air-gapped and day-2 guides named the same tag.

### Changed (breaking): the default build holds only the verified adapters

The published image, the release binaries and `make build` now contain the
`opensandbox`, `daytona` and `freestyle` adapters, the `remote` plugin
protocol and the dev-mode `devhost` and `fake`. The other 13 adapter kinds
are experimental and compile in only with the Go build tag
`experimental_adapters`: `agent-sandbox`, `cubesandbox`, `e2b`, `boat`,
`morph`, `vercel`, `fly`, `blaxel`, `aws-agentcore`, `azure-sandboxes`,
`azure-sessions`, `gcp-sandboxes` and `northflank`. Apart from
`agent-sandbox`, which ran live on a kind cluster, they have only been
tested against fake servers. No adapter code was removed, and CI still
builds, vets and tests it with the tag.

- **If you use one of the 13 kinds**, the next published image will not
  start with a config file that names it: the error names the pool, the
  kind and the build tag. A pool of such a kind added earlier through the
  API stays registered and reports `unavailable` with the same reason.
  Build the server with `go build -tags experimental_adapters`, or the image
  with `--build-arg GO_TAGS=experimental_adapters`
  ([provider catalog](docs/providers/README.md#what-the-server-contains)).
- `POST /v1/admin/pools` answers 400 `invalid_request` for these kinds on a
  default build.
- Helm: pools of these kinds are refused unless `server.experimentalAdapters`
  is `true`, which you set together with a `server.image` built with the
  tag.
- The dashboard, the console and `differently admin pool add --help` list
  only the default kinds. Experimental pools are added in the config file,
  with the CLI or through the API.
- `make verify` and CI gained `make experimental` (build, vet and test with
  the tag). The live tests of `agent-sandbox` and `cubesandbox` now need
  `-tags live,experimental_adapters`.

### Fixed (placement, scheduler and clients)

Found by reading the code, each with a test that fails on the old behaviour.
None has run against a live backend.

- Placement no longer treats a policy it could not read as a policy that
  does not exist. During a database error, a sandbox whose organization sets
  `external: never` or denies a pool could be placed with that scope left
  out. The sandbox now stays queued, and create, the placement explanation
  and `GET /v1/capabilities` answer 503 `provider_unavailable`.
- The reconciler never deletes or adopts a backend instance that carries no
  sandbox ID. The `daytona` and `freestyle` adapters check ownership
  themselves instead of trusting the provider's label or metadata filter,
  and Daytona's create reuses a sandbox only when its label carries the ID.
  A provider that ignored the filter would have had every sandbox in the
  account deleted as an orphan. The other provider adapters still rely on
  their backend's filter for the installation match.
- A negative `ttlSeconds` on create is rejected; it used to pass the
  `maxTTLSeconds` quota and give a sandbox with no expiry. A `PATCH` must set
  a positive `ttlSeconds`: 0 used to delete the sandbox within a second and
  now answers 400, so a client that ended sandboxes that way needs `DELETE`.
- A pool that stops answering no longer slows placement on the others. Pool
  probes and the reconciler ran on the scheduler loop and held it for their
  timeouts (5 s per probe, 30 s per list); they now run beside it.
- A delete or a TTL extension that lands while the scheduler is deciding now
  wins. Expiry, the reconciler's "failed" and crash adoption wrote the status
  without reading the record again, so an extended sandbox could still be
  expired and a deleted one could come back as running.
- OpenSandbox, Daytona and Freestyle are given the TTL plus five minutes as
  their own deletion deadline. Theirs counts from the create request and
  Differently's from the moment the sandbox is ready, so the backend deleted
  first and the sandbox ended as failed instead of expired.
- A pool keeps its working adapter when its credential cannot be read for a
  moment. One failed read used to leave the pool without an adapter until a
  later refresh. A deleted secret or file still takes the pool down, and a
  changed value still rebuilds the adapter.
- The CLI uses the dev server's operator token only for `localhost`,
  `*.localhost` and loopback addresses. It used to send it to any URL
  containing "localhost", and not to `127.0.0.1`.
- A streamed exec through the Go client (`differently sandbox exec`) is no
  longer cut off after ten minutes.
- The audit views show the latest events. `differently usage audit`, the
  dashboard and the console asked for the first page, which is the oldest
  events, so anything after the first 100 or 200 never appeared.
  `GET /v1/audit-events` takes `order=desc` (newest first) and `beforeSeq`;
  the TypeScript and Python SDKs take `order` and `beforeSeq`/`before_seq`.
- CI: the Python SDK job runs on `ubuntu-24.04`, the last runner image with
  a Python 3.9 build; on `ubuntu-latest` it failed at setup.

### Fixed (lifecycle)

- A sandbox being paused reports the new status `pausing` instead of `running`
  and refuses exec, file and port calls. A Fast Sandbox VM runs on for minutes
  after its memory dump, and what it did then was lost on resume while every
  call reported success. A resume during a pause calls it off on Fast Sandbox,
  keeping the sandbox as it is; on other backends it waits for the pause. A
  client that lists sandboxes by status needs to add `pausing`.
- Idle preemption no longer pauses sandboxes in use. Without an idle timeout of
  their own their activity was never recorded, so they all looked idle a minute
  after starting, and a running command now counts as activity until it ends.

### Added (capacity)

- A paused sandbox on a pool that checkpoints on pause
  (`lifecycle.pause-checkpoint`: OpenSandbox Fast Sandbox, Freestyle) gives
  its slot back. Resuming takes one again; on a full pool the resume waits in
  a queue (202) and runs when a slot frees.
- Pool preemption (`preemption.mode: idle | lru`) pauses running sandboxes to
  make room for waiting work; `preemptible: false` opts a sandbox out.
- Lifecycle limits `maxRunSeconds` and `maxPausedSeconds` (request, `PATCH`
  and operator defaults).
- Capacity metrics (`differently_pool_slots`, `differently_resume_wait_seconds`,
  `differently_preemptions_total` and more) and a capacity model,
  `cmd/differently-capsim`, with results in `docs/scheduling/capacity.md`.
- The TypeScript and Python SDKs take `maxRunSeconds`, `maxPausedSeconds`
  and `preemptible` on create and update, and return `pausedAt`,
  `slotReleased`, `resumeRequestedAt`, and a pool's `preemption` and
  `released`. The console marks queued resumes, released slots and idle
  sandboxes, and the Providers page counts paused sandboxes that hold no slot.
- `differently_pause_seconds{pool}`: how long each pause Differently asks for
  takes on its backend, the time a checkpointing pool needs to free a slot.
- `differently-capsim -pause` and `-resume`; the Workbot model's pause is the
  measured 182 s.

### Documentation

- `docs/research/fast-sandbox-pause-time.md`: where a Workbot desktop's
  pause on Fast Sandbox spends its time (memory dump, a checksum pass that
  reads the whole checkpoint back, a single-stream upload, all limited by
  the state-root disk), what was measured before and after leaving templates
  sparse (median 216 s → 180 s, resumes unchanged, state kept), ranked
  candidates, and two Fast Sandbox patches (sparse pull, parallel multipart
  upload). The pools guide gains "Shortening pauses"; `test/pause` holds the
  harness that measured it.
- `docs/research/fast-sandbox-shared-image-cache.patch`: stops Fast Sandbox's
  image cache GC deleting the checkpoints paused sandboxes resume from, which
  turned a 2 s resume into two minutes.
- `docs/deploy/azure-vms.md`: a verified install on two Azure VMs with Fast
  Sandbox microVMs, managed Postgres, ACR and Key Vault, serving OpenWork's
  Workbot computers, and what it took (guest kernel, template registry,
  Key Vault CSI on VMs, ACR token scopes, sandbox network policy).
- The OpenWork guide records the end-to-end run, Freestyle template slugs
  and OpenSandbox's maximum timeout; the e2e suite runs on installs with
  several pools and replicas, and gives Fast Sandbox checkpoints time.
- The README, roadmap, feature parity, end-to-end and keys pages, and the
  website now state the same verified results: the end-to-end suite on a
  Fast Sandbox pool, two-node k3s, and stored provider keys in use on Azure.
  The website lists capacity and the admin console, and its sidebar gains
  Capacity, Keys and providers, OpenWork and Maintaining.
- `AGENTS.md` and `docs/maintaining.md` record what building and releasing
  taught so far: where capacity, the console and the website live and how to
  check them, the lists a new provider kind touches, new traps (Fast Sandbox
  clock and checkpoints, template builds, zero times, CI on conflicting PRs),
  and how release tags and `main` syncs are done.

### Added (admin console)

- `console/`: an admin app built with Astro, separate from the server. It has
  a sidebar and pages for sandboxes, snapshots, API keys, providers, secrets,
  policies, usage, the audit log and the trust report. It builds to static
  files for any host (the browser holds the API key), or runs on Node with
  Better Auth sign-in, an email allowlist and optional GitHub, where only the
  console server holds the key. See [console/README.md](console/README.md).
- `cors.allowedOrigins` (Helm `config.cors.allowedOrigins`): exact origins
  that browsers may call the API from. Empty by default, so nothing changes
  unless you set it.
- The TypeScript SDK runs in browsers: it no longer imports `node:crypto`.

### Fixed (Fast Sandbox)

- A Fast Sandbox microVM's clock is set right after create and resume; it
  used to start at the time its template or checkpoint was written.
- Pause and snapshot on Fast Sandbox wait up to `checkpointTimeoutSeconds`
  (default 900) instead of the general three-minute ready timeout, which a
  4 GiB desktop's checkpoint could exceed.
- The `fastsandbox-1.2.0` recording was made again on a two-node cluster
  with Workbot's desktop template.

### Changed

- `GET /v1/capabilities` answers a tenant key with the pools its placement
  policies allow (denied, allowed, external and region rules, for the default
  classification); operator keys still see every pool. OpenWork's runner
  reads it to decide whether idle computers can be paused, so a pool the
  organization may not use no longer turns pausing off.

### Fixed (Daytona and Freestyle, run live)

The `daytona` and `freestyle` adapters ran against live accounts for the
first time (`go test -tags live`, and a Differently server). Daytona's VM
class has not run.

- Freestyle: the env file was written with a mode Freestyle reads as
  decimal, and rewriting a file left it owned by root, so commands could not
  read the sandbox env; stop's `poweroff` ran as a user who may not power
  off; and a stopped VM was booted again by Freestyle's automatic restart.
- Daytona: stop and start returned while still in progress; a command
  timeout was reported as `provider_unavailable` (now exit code 124); a
  repeated delete, or one during a stop, failed with `invalid_state`;
  snapshot delete sent the name where Daytona needs the id; and a snapshot
  was returned before it could be used.

### Fixed (Helm chart)

- A pool under `config.pools` can use a provider key stored in Differently
  (`credentials: {secret: name}`), as the server already allowed; the
  values schema refused it.
- An external pool declared under `config.pools` now opens server egress to
  `providerCIDRs` on 443, like `providers.*` does.
- The `preflight` init container gets `server.extraVolumeMounts` too, so a
  `file:` credential on a mounted volume (such as a Key Vault CSI mount)
  resolves there as it does in the server.
### Fixed (lifecycle)

- A stop, start, pause or resume now finishes on the backend and is recorded
  even when the caller stops waiting. A Fast Sandbox pause writes a full
  checkpoint (about three minutes for a 4 GiB desktop), so a client with a
  shorter timeout used to cancel it halfway: the backend went on pausing
  while Differently still showed the sandbox running.

## [0.1.0-alpha.2] — 2026-10-29

Second alpha, published as a GitHub pre-release. Not for production.
OpenSandbox pools come close to Freestyle on the Kubernetes runtime, Fast
Sandbox microVMs run live, idle sandboxes stop and wake, and 15 more
provider adapters join OpenSandbox. The managed-provider adapters are tested
only against fakes of each provider's API, and multi-node and managed
clusters are not verified yet (see the provider catalog and
`docs/roadmap.md`).

### Added (OpenSandbox parity with Freestyle)

- `runtime: kubernetes` for OpenSandbox pools. With the controller's snapshot
  registry, the pool offers stop/start with the disk kept (OpenSandbox's
  pause commits the root filesystem and frees the pod), disk snapshots and
  fork, and refuses a memory pause it cannot keep.
- `ports: signed`: port URLs through OpenSandbox's ingress gateway (route
  mode `uri`, Secure Access), signed and time-limited, with no header or key.
- `egress: none` or `allowlist` (`egressAllow`), enforced by OpenSandbox's
  egress sidecar; the pool advertises `network.egress-control`.
- Exec stdin on OpenSandbox pools, staged in a file the command reads.
- Helm values `opensandbox.runtime`, `ports`, `portScheme`,
  `portURLSeconds`, `egress` and `egressAllow`; the e2e test `TestPortURL`;
  the recording `kubernetes-registry-1.2.0`.

### Added (Fast Sandbox runtime)

- `runtime: fastsandbox` for OpenSandbox pools: Firecracker microVMs created
  from a Fast Sandbox template, pause/resume with memory kept, disk snapshots
  and fork. A sandbox's idle timeout becomes OpenSandbox's own idle policy
  (pause on idle, wake on access); the scheduler leaves those pools to it and
  the reconciler follows the backend's pauses and gateway wakes. New optional
  adapter interface `adapter.NativeIdler`.

### Fixed (Fast Sandbox, run live)

- `portScheme` now applies to every gateway endpoint OpenSandbox returns
  without a scheme, not only signed ones, so a Fast Sandbox gateway behind
  TLS in route mode `uri` gives `https://` port URLs and execd traffic.
  Before, those came back as `http://` on a TLS-only port.
- Fork on Fast Sandbox: a restore from a snapshot sends the pool's size
  (new pool config `poolCPU` and `poolMemory`), which OpenSandbox requires.
- Fast Sandbox ran live on one node (nested KVM): a `fastsandbox-1.2.0`
  recording replays in every `go test`, and the pools guide lists measured
  timings with Workbot's desktop and the gaps found, each marked as an
  OpenSandbox limitation or not built yet.

### Added (idle auto-stop)

- `idleTimeoutSeconds` on sandboxes (create and `PATCH`) and
  `defaults.idleTimeoutSeconds`: the scheduler leader pauses (pools that keep
  memory) or stops (disk kept) a sandbox with no exec, file, port or
  keepalive call for that long, and the next such call wakes it. A sandbox a
  caller stopped or paused is never woken this way. New
  `POST /v1/sandboxes/{id}/keepalive`, sandbox fields `lastActivityAt` and
  `idledAt`, SDK and CLI (`--idle-timeout`) support, and audit event
  `sandbox.idled` / `sandbox.woke`.

### Added (provider catalog)

- `docs/providers/`: 26 providers, each with a tested status (verified live,
  tested with a fake server, documented, or not supported), capabilities,
  configuration and exactly what was tested, and a guide to adding one.
- A new adapter kind can no longer become private by omission: only
  `remote`, `devhost` and `fake` default to private, and a test fails until
  every kind is in exactly one trust list.
- `vercel` (Vercel Sandbox) and `fly` (Fly.io Machines) adapters, always
  external; pages for Modal, Cloudflare and Sprites (documented: a `remote`
  plugin). Tested with fake servers, not live accounts.
- `boat`, `morph` (always external) and `e2b` (declared trust: it is
  self-hostable) adapters; a page for CodeSandbox (documented). Tested with
  fake servers, not live accounts.

### Added (cloud providers' own sandboxes)

- Adapters for the cloud providers' sandbox services, each tested against a
  fake server built from the provider's published API (not yet live):
  `aws-agentcore` (Amazon Bedrock AgentCore Code Interpreter),
  `azure-sandboxes` (Azure Container Apps Sandboxes), `azure-sessions`
  (Azure Container Apps dynamic sessions, Python code-interpreter pools),
  `gcp-sandboxes` (Google Cloud Agent Platform shell sandboxes) and
  `northflank`. Pools of these kinds must declare `trust` (external, or
  private if the operator's policy treats their own cloud account so).
- Cloud IAM credentials without SDKs: Microsoft Entra ID (client secret or
  workload identity federation), Google service-account keys, and AWS
  Signature Version 4, in `internal/adapters/cloudhttp`.
- Provider pages in `docs/providers/` for these, plus AgentCore Runtime and
  GKE Agent Sandbox (documented, no adapter).

### Added (self-hosted runtimes)

- `agent-sandbox` pools: Sandboxes from kubernetes-sigs/agent-sandbox, or
  SandboxClaims on a warm pool, through the Kubernetes API with no client-go
  dependency; exec and files over WebSocket `pods/exec` (stdin and
  streaming included); stop/start with a per-sandbox volume. Checked live on
  kind with agent-sandbox v1.0.8.
- `cubesandbox` pools: CubeSandbox's KVM microVMs through its E2B-compatible
  CubeAPI and envd: exec (streamed), files, pause/resume, memory snapshots
  and fork. Tested with a fake server; not run against CubeSandbox yet.
- Provider pages `docs/providers/agent-sandbox.md`, `cubesandbox.md` and
  `microsandbox.md` (not supported: no self-hosted server API since its
  rewrite).

### Added (Blaxel provider)

- `blaxel` adapter for Blaxel sandboxes (always `trust: external`): exec
  and streamed exec, files, stdin, token-protected port previews and a TTL
  backstop. Tested against a fake server built from Blaxel's published
  specs, not a live account.
- Provider pages for Blaxel, Runloop (not supported: the service is
  winding down), Beam and Koyeb (documented: a `remote` plugin on their
  SDKs) under `docs/providers/`.

### Added (end-to-end checks for microVM pools)

- `TestPauseKeepsMemory`, `TestIdlePauseAndWakeThroughPortURL`,
  `TestMemorySnapshot` and `TestDesktopStreams` (VNC over a port URL's
  WebSocket), each skipped where the pool lacks the feature. The suite runs
  against Fast Sandbox pools by template (`DIFFERENTLY_E2E_TEMPLATE`), checks
  a microVM guest's size instead of cgroup limits, and expects Fast Sandbox's
  precise refusals of sandbox env and of a template the pool does not serve.

### Fixed (found against real OpenSandbox runtimes)

- A sandbox whose image cannot be pulled no longer marks its pool unhealthy
  for every other tenant (which could move their work to another pool or
  external provider). The Docker runtime's failed pull fails the sandbox
  after one attempt; the Kubernetes runtime's pod-ready timeout is retried
  as this sandbox's failure (new adapter error `sandbox_failed`), not a
  provider outage.
- Pause on a runtime that accepts it but never starts it (the Kubernetes
  runtime without a snapshot registry) returns `unsupported_operation` after
  30 s instead of `provider_unavailable` after 3 minutes; snapshots without a
  registry say so instead of reporting an outage.
- A sandbox being deleted on the Kubernetes runtime is treated as gone
  instead of as pending.
- The Helm chart's default `opensandbox.apiURL` and NetworkPolicy now match
  OpenSandbox's own chart (namespace `opensandbox-system`, port 80).
- A sandbox whose create outlived the provision timeout stayed
  `provisioning` and was provisioned again on every scheduler tick: the retry
  ran on the expired context, so its PostgreSQL writes failed. Only the
  backend call is bounded by the timeout now.

### Security

- `devhost` refs must match the generated ID pattern; before, `..` reached
  the adapter root, so deleting it removed the root.
- Sandbox file reads from the API and the adapter protocol are served as
  downloads (`Content-Disposition: attachment`, `nosniff` and a sandbox CSP),
  so browsers never render sandbox content on the API origin.
- The SDKs trim trailing slashes from the base URL without a backtracking
  regular expression.

### Changed

- OpenSandbox pools no longer advertise `ports.expose` by default: their
  direct endpoints are runtime-internal addresses (`host.docker.internal`,
  pod IPs).
- The end-to-end suite adapts to the pool's capabilities, adds
  `TestUnpullableImageKeepsPoolHealthy`, and runs against any deployment
  (`OPENSANDBOX_E2E_INTERNAL_URL`, `DIFFERENTLY_E2E_POOL`).
- CI approves a pull request from this repository once every CI job passes,
  which satisfies `main`'s one-approval rule; forks are never approved and a
  new push dismisses the approval.
- Documentation: a maintainer guide (`docs/maintaining.md`), deployment
  guides for any cloud or bare metal with a verified single-VM recipe, the
  provider catalog, and a website and README that describe the project
  plainly. The internal architecture decision records were removed.

### Verified

- OpenSandbox's Docker runtime (arm64, Colima) and Kubernetes runtime
  (single-node k3s on Azure, installed with Helm): the end-to-end suite
  passes 14/14, including stop/start, snapshots and fork through a snapshot
  registry, signed port URLs (WebSockets included), egress policy, stdin, and
  idle auto-stop with wake.
- Fast Sandbox on one node (nested KVM on Azure), with OpenWork's Workbot
  desktop through Differently: create in 1.2 s, the desktop streamed over the
  HTTPS port URL, pause in about 3 minutes and resume in 0.9 s with memory
  kept, and an idle sandbox woken by a port request in 0.67 s. A partial
  end-to-end run passed files and pause/resume; fork failed on a 1 vCPU,
  1 GiB template (not yet diagnosed), and the port URL, idle-wake, memory and
  desktop checks did not run.
- The `agent-sandbox` adapter against agent-sandbox v1.0.8 on a kind cluster.
- OpenWork's Workbot computers through Differently as a sandbox gateway,
  behind a flag.
- Recorded runs of the Docker, Kubernetes (with and without a snapshot
  registry) and Fast Sandbox runtimes replay in every `go test`.
- Not verified: the managed-provider adapters against live accounts (each is
  tested against a fake of its provider's published API), multi-node clusters
  and node drains, and managed EKS, GKE and AKS.

## [0.1.0-alpha.1] — 2026-10-28

First alpha, published as a GitHub pre-release for early testing. Not for
production: OpenSandbox's Kubernetes and Fast Sandbox runtimes, real
clusters and live Daytona/Freestyle accounts are not verified yet (see
`docs/roadmap.md`). The end-to-end suite covers the real stack against an
OpenSandbox server on its Docker runtime.

### Added

- Control plane (`differently-server`):
  - v1 API, API keys with scopes, organizations and projects;
  - atomic quota admission and activation, fair queueing;
  - policy-driven placement with fail-closed external providers;
  - scheduler and reconciler;
  - tamper-evident audit chain, trust report, usage estimates;
  - Prometheus metrics, built-in dashboard;
  - memory and Postgres stores.
- Adapters:
  - `opensandbox`, the default private runtime: OpenSandbox servers as
    pools with operator-declared trust and isolation, covering create, exec
    and streamed exec, files, pause/resume, snapshots, fork and port
    endpoints;
  - Daytona, Freestyle;
  - `remote` (plugin protocol);
  - `devhost` (dev only).
- CLI (`differently`), Go, TypeScript and Python SDKs, OpenAPI 3.1 spec.
- Helm chart for the control plane, with an `opensandbox` block that
  registers an existing OpenSandbox server as the default pool; AWS
  Terraform module.
- End-to-end suite (`make e2e`): Postgres, the server and an OpenSandbox
  server in Docker, driven through the public API.
- Templates can map one name to each pool's own image (`templates[].images`),
  so a template routes to OpenSandbox, Daytona or Freestyle; placement only
  considers pools the template lists.
- `opensandbox` pools: `lineEndings: kept` gives byte-exact exec output with
  `execd` release-1.2.0 or later, and a TTL change moves OpenSandbox's own
  expiry (`renew-expiration`).
- [OpenWork on Differently](docs/guides/openwork.md): OpenWork's sandbox
  contract mapped onto this API.
- Documentation: architecture RFC, ADRs, security model, adapter spec,
  placement policy, feature parity, deployment guides, roadmap and backlog.
- Provider credentials stored in Differently:
  - `PUT /v1/admin/secrets/{name}` stores a Daytona, Freestyle, OpenSandbox
    or plugin key sealed in Postgres (migration `0004_secrets.sql`);
    `GET /v1/admin/secrets` lists and `DELETE /v1/admin/secrets/{name}`
    removes. Listings show fingerprints and the pools using each
    secret, never values. A secret in use cannot be deleted;
  - pools reference a stored key as `credentials: {secret: name}`, and
    `PATCH /v1/admin/pools/{name}` can move an API-registered pool to another
    `credentialRef`;
  - replacing a stored value, or the file behind a `file:` reference, takes
    effect within about 5 seconds on every replica, without a restart.
    `env:` still needs a restart;
  - config `secrets.keyEnv` (default `DIFFERENTLY_SECRETS_KEY`) and
    `secrets.keyFile`. Without a key, storing fails with `invalid_state`.
- `POST /v1/admin/pools/{name}/use` sends new sandboxes to one pool by
  draining the others; running sandboxes stay. An external pool needs the
  global policy's approval, or `approveExternal`.
- `POST /v1/api-keys/{id}/rotate` replaces a key with a grace period of up to
  7 days, and `GET /v1/api-keys/{id}` reads one key.
- The surfaces for these:
  - CLI: `admin secret put|list|delete`, `admin pool add` (with
    `--api-key-stdin` or `--secret`), `admin pool use`, `key rotate`,
    `key get`, and `key list` as a table;
  - the dashboard's Add provider, Use for new sandboxes, Secrets and Keys
    views;
  - rotation and secrets in the Go, TypeScript and Python SDKs.
- Helm:
  - `secrets.enabled`, `secrets.existingSecret` and `secrets.existingSecretKey`.
    By default the chart generates the key once, in
    `<fullname>-secrets-key`, and keeps it across upgrades and uninstalls;
  - `networkPolicy.server.egress.runtimeProviders` for providers added at
    runtime.
- Guide: [keys and providers](docs/guides/keys-and-providers.md).

### Changed

- OpenSandbox replaces Differently's own Firecracker node agent as the
  private runtime.
  The following were removed before any release:
  - `differently-agent`, `differently-guest` and the `firecracker` adapter;
  - agent registration, heartbeats and per-agent secrets;
  - the guest image scripts and systemd units.

  The server's config parser and the Helm schema reject the removed
  settings (`auth.agentTokenEnv`, `scheduler.agentTimeoutSeconds`,
  `agent.*`). Postgres migration `0002` drops the `agents` table.
- The trust report shows each pool's declared isolation and states that
  isolation and egress come from the backend runtime, not from Differently.

- An `Idempotency-Key` names a live sandbox: once that sandbox is terminated
  or failed, the same key creates a new one (Postgres migration `0003`).

### Security

- `audit.failClosed` refuses state-changing requests that cannot be audited;
  `differently_audit_append_failures_total` counts audit failures.
- `metrics.listen` serves `/metrics` on its own port; the Helm chart does this
  by default (port 9091), keeping metrics off the ingress.
- Stored provider credentials:
  - Values are sealed with AES-256-GCM, with the secret's name bound in,
    under a 32-byte key-encryption key that never enters the database. A
    database dump alone reveals no stored credential.
  - The key is now critical. Losing it makes every stored credential
    unreadable, and the key plus a database copy opens them all. Back it up
    apart from database backups. It cannot be rotated yet.
  - Storing, replacing and deleting are `admin`-only and audited
    (`secret.put` with the fingerprint, `secret.delete`).
- Rotating an API key requires being able to grant every scope it holds,
  and is audited as `key.rotate`.
- Known gaps, not yet fixed:
  - with more than one server replica, pool changes made through the API
    (`use`, drain, undrain, `PATCH`, new pools) reach the other replicas
    only after a restart (backlog E0.36);
  - the trust report does not list `secret.*` events among recent admin
    actions (E0.37).

### Fixed (found by the end-to-end suite)

- `start` refused every request after the first one: the lifecycle handler
  reused state between requests.
- The reconciler could correct a sandbox in the middle of a change. It now
  waits 30 seconds after any change, and follows the backend's state: a
  sandbox that stopped behind the control plane's back is reported `stopped`.
- `differently sandbox list -o json` printed an object instead of an array
  for a single sandbox.

### Verified

- End-to-end suite against OpenSandbox 1.2.0 (Docker runtime) on arm64
  Colima: 10/10, twice. Not yet verified:
  - OpenSandbox's Kubernetes and Fast Sandbox runtimes;
  - x86_64 hosts and real clusters;
  - live Daytona and Freestyle accounts;
  - stored provider credentials, switching providers and API key rotation
    beyond unit and in-process API tests: no live provider account, real
    cluster or multi-replica run yet.

[Unreleased]: https://github.com/different-ai/differently/compare/v0.1.0-rc.4...pre-release
[0.1.0-rc.4]: https://github.com/different-ai/differently/releases/tag/v0.1.0-rc.4
[0.1.0-rc.3]: https://github.com/different-ai/differently/commit/e5bb1d6937168b64be1b0fe375c60d2a219d1e19
[0.1.0-rc.2]: https://github.com/different-ai/differently/releases/tag/v0.1.0-rc.2
[0.1.0-rc.1]: https://github.com/different-ai/differently/releases/tag/v0.1.0-rc.1
[0.1.0-alpha.9]: https://github.com/different-ai/differently/releases/tag/v0.1.0-alpha.9
[0.1.0-alpha.8]: https://github.com/different-ai/differently/releases/tag/v0.1.0-alpha.8
[0.1.0-alpha.7]: https://github.com/different-ai/differently/releases/tag/v0.1.0-alpha.7
[0.1.0-alpha.6]: https://github.com/different-ai/differently/releases/tag/v0.1.0-alpha.6
[0.1.0-alpha.5]: https://github.com/different-ai/differently/releases/tag/v0.1.0-alpha.5
[0.1.0-alpha.4]: https://github.com/different-ai/differently/releases/tag/v0.1.0-alpha.4
[0.1.0-alpha.3]: https://github.com/different-ai/differently/releases/tag/v0.1.0-alpha.3
[0.1.0-alpha.2]: https://github.com/different-ai/differently/releases/tag/v0.1.0-alpha.2
[0.1.0-alpha.1]: https://github.com/different-ai/differently/releases/tag/v0.1.0-alpha.1
