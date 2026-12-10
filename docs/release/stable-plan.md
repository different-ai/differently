# The plan for v0.1.0

This page says what Differently is aiming at for its first stable release,
in what order, and what has to be true before the tag. The owner set the
direction on December 10, 2026. It is the priority for everyone who changes
Differently, people and coding agents alike. Read it before choosing or
shaping work.

The [readiness record](https://github.com/different-ai/differently/blob/pre-release/docs/release/v0.1.0-readiness.md) says what each release
candidate verified. This page says what is left and why.

## The direction

1. **One product.** Differently is what a team needs to run agents, and the
   applications around them, on infrastructure it controls. Sandboxes and
   application stacks are two parts of that, set up from one file.
2. **Lead with sandboxes.** Sandboxes are what a person reads about first,
   tries first and adopts first. Every first-contact page opens with them.
3. **Design for all of it.** The whole requirement is designed and built:
   sandboxes and stacks, on AWS, Google Cloud and Azure, on a Kubernetes
   cluster and on each cloud's container service. Knowing the whole
   requirement is what lets the work be ordered. Nothing leaves the scope.
4. **Write for the target.** Product choices and the words on the website
   are made for the product v0.1.0 will be. A row that has not run yet is a
   task on this page. It is not a reason to narrow the scope, to relabel a
   part as a preview, or to hedge a sentence.
5. **Prove all of it before stable.** Every row of the
   [matrix](#the-matrix) runs in a real account, on all three clouds, in
   different configurations, before `v0.1.0` is tagged.
6. **OpenWork runs on it.** The OpenWork team uses Differently for its own
   sandboxes and its own deployments, on every cloud, for weeks before the
   tag. What that finds becomes pull requests.

## What this means for your work

These rules apply to every change, review and recommendation.

- **Do not decide by today's state.** When something has not run on a
  cloud, the answer is to run it, by adding or doing the row below. Do not
  propose cutting it, hiding it, or calling it experimental for that
  reason. The exclusions the owner already accepted are listed in the
  [readiness record](https://github.com/different-ai/differently/blob/pre-release/docs/release/v0.1.0-readiness.md#supported-scope-and-owner-decisions)
  and stay as they are.
- **Order work by this page.** Sandboxes on all three clouds come first,
  then stacks on all three, then OpenWork on both. Work for a later phase
  can go on in parallel when it does not slow an earlier one.
- **New surface waits.** A new platform, need, provider or console area
  waits until the matrix has passed, unless a run or OpenWork's own use
  needs it.
- **Say what Differently does, plainly.** First-contact pages describe the
  product in positive sentences. They do not list what has not run.
- **Keep the evidence in one place, and keep it true.** What ran, where,
  when and with which versions goes in the matrix below, in
  [verifying stacks](../stacks/verification.md) and in the readiness
  record. Never write that something ran when it did not. A sentence with a
  date and a cloud in it is written after the run, from the run's record.
- **Every run can be repeated.** A run is a script under
  [`scripts/e2e`](../../scripts/e2e), with the cost printed first and the
  cleanup at the end, so a person or an agent in another account can run
  the same row.
- **Ask before spending or crossing a repository.** A run that creates
  billable resources needs the owner's yes for that cloud. A change in the
  OpenWork repository needs the owner's go-ahead. A tag is the owner's.

## What people read first

Every first-contact page follows one order. The pages are the README and
its picture, the website's first page, `differently --help`, the
[agents guide](../guides/agents.md) with `agents.txt`, the agent skill, the
explainer, the quickstart and the FAQ.

1. **Sandboxes.** One API for a sandbox, wherever it runs. Policy decides
   the pool, quotas hold per organization and project, and every placement
   is explained and recorded.
2. **Then the applications around them.** The same setup file deploys an
   application from its Helm chart into the same cloud account, with the
   database, cache and buckets it needs, on a cluster or with no cluster.
3. **It is yours and it is local.** The CLI works with the cloud sign-ins a
   person already has. There is no hosted service, no account and no
   telemetry. `differently discover` only reads, and `differently diff`
   shows every change before `differently apply` makes it.
4. **Where it has run.** One table, the matrix on this page, linked from
   every first-contact page.
5. **Run it in your own account.** One command for each row, with what it
   creates, what it costs and how it is removed.

The headline leads with sandboxes and names the rest as the next step, for
example: *Run your agents' sandboxes on infrastructure you control. Then
deploy the applications around them, from one file you review first.*

The agents guide gets a short section for an agent that was asked to
evaluate Differently, since an agent is often the first reader. It answers
four questions in this order: what Differently is for, where to start, what
has run where, and how to run any row in the person's own account.

## The matrix

Each cloud runs every row. The configurations differ between clouds on
purpose. Anything cloud-specific (identity, buckets, DNS, certificates, the
install path) runs on every cloud. Anything that is the same everywhere
(the database engine, a new or an existing network, who runs updates) runs
on at least one cloud for each value.

A box is ticked when the run is recorded with its date, versions and
commands. Runs before the stable candidate are repeated on the candidate
where the code under them changed.

### Sandboxes

| Row | AWS | Google Cloud | Azure |
|---|---|---|---|
| **S1** One Linux VM with k3s and OpenSandbox | EC2 | Compute Engine | Ran 2026-10-29, end-to-end suite 14 of 14 |
| **S2** A managed cluster from `differently cloud apply`, OpenSandbox's Kubernetes runtime, the whole end-to-end suite | EKS, two replicas with managed Postgres | GKE, one pod with SQLite. One sandbox ran 2026-12-04 | AKS, two replicas with managed Postgres |
| **S3** On that cluster: signed port URLs, snapshots and fork, egress policy, the node's metadata endpoint closed to a sandbox, idle stop and wake | EKS | GKE | AKS |
| **S4** An existing cluster, with `differently cloud opensandbox --context` | EKS | GKE | AKS |
| **S5** The install wizard, from nothing to a first sandbox | EKS | GKE | AKS |
| **S6** A Fast Sandbox microVM pool, with a node drain and more than one KVM node | one of AWS or Google Cloud | | Ran 2026-10-29 on one node, 14 of the then 18 tests |
| **S7** A portable workspace moved to this cloud and back | to and from AWS | Ran 2026-12-01 with Azure | Ran 2026-12-01 with Google Cloud |
| **S8** Private first, with overflow to Daytona and Freestyle where policy allows, and a private-only request refused there | one cloud | | |

The laptop, the Docker host and a local Kubernetes cluster run in CI on
every pull request, and they stay there.

### Application stacks

Every cell runs the same steps: `diff`, `apply`, the address answers over
HTTPS, an update through a signed feed, a failed migration held and rolled
back, a rotated credential, a snapshot before an update, `differently
remove`, `differently cloud destroy`, and the account checked empty.

| Row | AWS | Google Cloud | Azure |
|---|---|---|---|
| **A1** A stack on the target's cluster | EKS in an existing network, managed Postgres, a cache and a bucket, the updater in the cluster as its own identity, a Route 53 entry | GKE in a new network, managed MySQL, a cache and a bucket, the updater in the cluster, a Cloud DNS entry. Ran 2026-12-04 and 2026-12-09 without the DNS entry | AKS, installed from a browser with an approval link, managed MySQL, a cache, a bucket through the S3 gateway, an Azure DNS entry |
| **A2** A stack with no cluster | ECS on Fargate in a new network, managed MySQL and a bucket, the health job, updates from a schedule of the team's with `differently update --due`, the certificate through a DNS entry | Cloud Run in an existing network, managed Postgres and a bucket, deployed from GitHub Actions with `differently setup ci github` | Container Apps, installed from a browser, managed Postgres, a bucket through the S3 gateway |
| **A3** An account with narrow rights: a person who may only deploy into one namespace or one resource group | one run | Ran 2026-12-09 on GKE | one run |
| **A4** A rendered folder applied with `differently apply --from` | | one cloud | |
| **A5** A custom domain at Cloudflare, from the install wizard | | one cloud | |

### OpenWork on Differently

| Row | What runs | State |
|---|---|---|
| **D1** | Workbot's computers go through Differently for the OpenWork team's own organization, switched on and left on | Ran once, 2026-10-29. To switch on again and keep on |
| **D2** | OpenWork deployed from its own chart by `differently apply` | Google Cloud ran 2026-12-04 and 2026-12-09. AWS and Azure to run |
| **D3** | OpenWork's pods start sandboxes in the same installation, with a key for one project | Ran once on GKE, 2026-12-04. To run on all three clouds |
| **D4** | An OpenWork installation the team itself uses runs on Differently for at least two weeks and takes every update through OpenWork's signed feed | To start after D2 passes on its cloud |

## The checklist, in order

### Phase 1. Sandboxes on all three clouds

- [ ] **M1** First-contact pages follow [what people read first](#what-people-read-first): the README and its picture, the website's first page, `differently --help`, the agents guide, the skill, the explainer, the quickstart and the FAQ.
- [ ] **M2** The matrix is one table on the website, and every first-contact page links to it.
- [ ] **M3** The agents guide has the section for an agent asked to evaluate Differently.
- [ ] **B1** The runtime `differently cloud opensandbox` and `cloud apply` install gives signed port URLs and snapshots with fork, so row S3 needs no step by hand.
- [ ] **B2** The install wizard serves AWS as it serves Google Cloud and Azure.
- [ ] **B3** One reviewed flow goes from a target to a first sandbox on each cloud: the cluster, the runtime, the server and the pool.
- [ ] **B4** `scripts/e2e` has a sandbox script for each cloud beside the stack scripts. Each prints `differently cloud estimate` first, runs the end-to-end suite against the installation and ends with `differently cloud destroy`.
- [ ] **S2 to S5 on Google Cloud**, then **on AWS**, then **on Azure**.
- [ ] **S1** on EC2 and Compute Engine, and again on Azure.
- [ ] **S6** Fast Sandbox on the current build, with a node drain and a second KVM node.
- [ ] **S7** and **S8**.
- [ ] **D1** Workbot's computers through Differently, on for the OpenWork team.

### Phase 2. Stacks on all three clouds

- [ ] **A1** on AWS and on Azure, and the DNS entry on Google Cloud.
- [ ] **A2** on each cloud. This is the first run of each container service in a real account.
- [ ] **A3**, **A4** and **A5**.
- [ ] Each run's findings are fixed and the row is run again before it is ticked.

### Phase 3. OpenWork on all of it

- [ ] **D2** and **D3** on AWS and Azure, and again on Google Cloud with the candidate.
- [ ] **D4** two weeks on at least one cloud, with every update taken through the feed.
- [ ] OpenWork's update feed is signed by its release job, so no feed is signed by hand.

### Phase 4. The stable release

- [ ] Every row above is ticked on one unchanged candidate, or the owner has waived it in writing in the readiness record.
- [ ] The remaining gates in the readiness record are closed: the compatibility promise, the published SDK packages, and the upgrade from the last candidate.
- [ ] The website says where Differently has run from the matrix, with nothing left to add.
- [ ] The owner approves the merge into `main` and the signed `v0.1.0` tag.

## How the work is run

- **One target for each cloud and platform.** A cloud's sandbox rows and
  its stack rows share a target where they can, so a cloud is created once
  per phase and destroyed at the end of it.
- **One session for each cloud.** The three clouds run in parallel. Each
  session owns its target and its cleanup, and reports findings to the
  session that leads the phase.
- **Fixes land in batches.** The fixes a run finds are merged together
  after a trial merge and the tests, as the fixes from the first Google
  Cloud run were.
- **A candidate follows a phase.** A release candidate is cut when a
  phase's rows pass, with the rows it covers named in the readiness record.
- **A run leaves a record.** Each script writes what it ran, the versions,
  the date and the result. The matrix and the website are filled from those
  records, so a claim and its evidence cannot drift apart.

## What stays with the owner

- The yes for each cloud before anything billable is created, with the
  estimate and the cleanup named.
- Changes in the OpenWork repository, and the moment D1 is switched on.
- Each tag, each waiver and the merge into `main`.
- The date. This page sets the order and the gates, and no deadline.
