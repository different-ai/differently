# Guidance for coding agents

This file is the entry point for automated contributors (and a quick primer
for humans). It is about changing Differently. If you were asked to install,
try, deploy or call Differently instead, read
[docs/guides/agents.md](docs/guides/agents.md), which is also served as
<https://different-ai.github.io/differently/agents.txt>.

## Current priority

The first stable release, `v0.1.0`, is the priority, and
[docs/release/stable-plan.md](docs/release/stable-plan.md) is its plan and
checklist. Read it before choosing or shaping work. In short:

- Differently is one product. Lead with deploying sandboxes, and design and
  build for all of it: sandboxes and application stacks, on AWS, Google
  Cloud and Azure, on a cluster and with no cluster.
- Tell the story in steps. The first screen of every first-contact page
  says Differently solves the person's sandbox need and how to get one
  running. Running sandboxes for a team comes next, then the applications
  around them, then the reference. Put each sentence at its step.
- Differently is modular: start with the least that meets the need, and add
  a piece when a need appears. Show each addition as the need, what to add
  and what it requires, and recommend the smallest setup that fits. One
  server needs no database and no Kubernetes; `make first-contact` fails a
  first-contact page that says it does.
- Make product choices and write first-contact pages for the product
  `v0.1.0` will be. Something that has not run on a cloud yet is a row to
  run on that page. It is not a reason to cut it, hide it, call it a
  preview or hedge a sentence.
- Before the tag, every row of the plan's matrix runs in a real account on
  all three clouds, in different configurations, and the OpenWork team runs
  its own sandboxes and deployments on Differently.
- Order work by the plan: sandboxes on three clouds, then stacks, then
  OpenWork on both. New surface waits unless a run or OpenWork's own use
  needs it.
- What ran, where and when stays in one place and stays true: the plan's
  matrix, [verifying stacks](docs/stacks/verification.md) and the
  [readiness record](docs/release/v0.1.0-readiness.md). Never write that
  something ran when it did not.
- A run that creates billable resources needs the owner's yes for that
  cloud, and a change in the OpenWork repository needs the owner's
  go-ahead.

## Where to work

- Branch from `origin/pre-release` as `<type>/<outcome>` and open the PR
  against **`pre-release`**: `gh pr create --base pre-release`. The
  repository's default branch is `main`, so the base must be explicit.
- Never push to or open feature PRs against `main`; releases reach `main` only
  through a release PR (see CONTRIBUTING.md).
- When CI is green you may merge your own PR into `pre-release`
  (`gh pr merge --squash`). `pre-release` has no required checks, so
  `--auto` cannot wait for CI there: check the run, then merge. CI's
  `approve when CI passes` job approves same-repository PRs once every job
  is green; that approval is what `main`'s ruleset needs for release and
  sync PRs ([releasing](docs/maintaining.md#releasing)).
- CI (`ci.yml`) is the quick run, a few minutes: format, vet, the Go tests
  without the race detector, the chart and Compose lints, the stack people
  install started once, the console and the SDKs. A PR into `pre-release`
  runs only the jobs its changed paths need (`.github/scripts/changes.sh`),
  and skipped jobs count as passed
  ([what CI runs](docs/maintaining.md#what-ci-runs)).
- The slow checks are `deep.yml`, and no merge or release waits for them:
  the race detector, Postgres, the end-to-end suite, the kind clusters, the
  published image, the image builds. They run each night on `pre-release`
  and after a push to `main`. When your change could break one of them
  (scheduler, store, server start-up, the deploy path of stacks, anything a
  cluster runs), start them on your branch with `make deep REF=<branch>`
  before you merge, and say in the PR that they ran
  ([the deep checks](docs/maintaining.md#the-deep-checks)).
- One focused outcome per PR, Conventional Commit title, `git commit -s`.

## Before you push

```bash
make verify
```

It is CI's quick run with the race detector on: gofmt, go vet, Go tests
with `-race` (`make test-fast` runs them without), the same build and vet with
`-tags experimental_adapters` and the tests of the packages that tag changes
(`make experimental`), the SDK tests, the
Helm lint and the Compose file's static checks (`make compose-lint`),
including the replay of recorded OpenSandbox runtimes. For changes touching
`internal/store` or `internal/server`, also run `make test-postgres` (the
store conformance suite and the server acceptance scenarios on Postgres). For `console/`, run
`npm run typecheck && npm run build && npm run build:server` there; for
`site/` or any page it publishes from `docs/`, `npm run build` in `site/`
(it fails on a broken link). For anything a real
backend or cluster could break, pick the cheapest rung of the verification
ladder in [docs/maintaining.md](docs/maintaining.md#prove-a-change-at-the-right-cost)
that covers it, and say in the PR what did not run.

## Map

- Contracts: `pkg/api` (wire types and error codes), `pkg/adapter`
  (backend contract), `api/openapi.yaml` (HTTP). A new field or route also
  goes into both SDKs (`sdk/typescript`, `sdk/python`) and, where people
  see it, the dashboard and the console.
- The SDK packages: `scripts/sdk-packages.sh` builds what npm and PyPI get,
  `test/sdk/check.sh` installs it and runs a sandbox (`make sdk-packages`,
  CI's `sdk packages` job), and `release.yml` publishes it once a registry is
  set up ([publishing the SDKs](docs/maintaining.md#publishing-the-sdks)). A
  new file in either package that the check does not expect fails it.
- Placement and security decisions: `internal/policy`, `internal/auth`,
  `internal/store` (atomic admission/activation). Treat changes here as
  security-sensitive and keep the tests in `internal/server/server_test.go`
  (acceptance scenarios A–L) green.
- Backends: `internal/adapters/*` (`opensandbox` is the default private
  runtime; Differently runs no sandboxes itself), `internal/wiring` (adapter
  factories), `internal/pools`. The default build holds `opensandbox`,
  `daytona`, `freestyle`, `remote`, `devhost` and `fake`. Every other
  adapter, and the `cloudhttp`, `pyshell` and `shellcmd` helpers, carries
  `//go:build experimental_adapters`: a plain `go build`, `go vet` or
  `go test` does not see them, so use `make experimental` when you touch
  them or anything they share (`httpx`, `pkg/adapter`). The real-stack suite is `test/e2e`
  (`make e2e-prepare e2e-up e2e`, or against any install).
- Acid test: `internal/acid` (levels 0–2 of [the acid test](docs/acid-test.md)),
  `cmd/differently-acid` to run it against a configured pool, and
  `internal/acid/acidtest` to run it from an adapter's tests against a fake
  of its API. A new adapter should pass level 0 against its fake.
- Recorded runtimes: `internal/adapters/opensandbox/testdata/recordings`,
  replayed by `TestReplayRecordings`; re-record with the live test after an
  OpenSandbox upgrade or a new adapter call.
- The stack people install on one Docker host: `deploy/compose/compose.yaml`
  (published images, both config files inside it, secrets from a `.env`
  the guide generates; the site serves it as `/compose.yaml`),
  [docs/deploy/docker.md](docs/deploy/docker.md), and
  `test/compose/check.sh`, which starts it and runs a sandbox
  (`make compose-check-built`, CI's `docker host stack` jobs; with
  `COMPOSE_CHECK_FLAGS=--gvisor` on a host with `runsc`, the gVisor profile
  and its network block, probed from inside a sandbox). It is
  separate from `test/e2e/compose.yaml`, which builds from the checkout
  and uses fixed test credentials.
- Stores: `internal/store` holds the contract, the registry of drivers
  (`store.Register`) and the memory store; `internal/store/file` keeps that
  store's state in files by taking the changes it records,
  `internal/store/sqlite` is the postgres driver's queries in SQLite's
  dialect (a change to one usually belongs in both), and
  `internal/store/postgres` is the shared one
  ([store drivers](docs/adapters/stores.md)). Every write in `memory.go`
  goes through `put`, `drop` or `note`, or the file driver loses it.
- What apply installs on a cluster: OpenSandbox
  (`cmd/differently/install_opensandbox.go`) and, with `runtime.ingress`,
  the ingress controller and certificate issuer
  (`cmd/differently/install_ingress.go`: IngressClass and ClusterIssuer
  `differently` on every cloud, per-cloud load balancer annotations in
  `ingressServiceAnnotations` only). `make ingress-check` proves it on kind.
- Stored credentials: `internal/secrets` (sealed values, `secret:` refs).
- Capacity: `internal/scheduler/capacity.go` (slots, resume queue,
  preemption, lifecycle limits) and its model `internal/capsim`
  ([capacity](docs/scheduling/capacity.md)). `internal/loadsim` runs the whole
  control plane in one process against fake backends with simulated users;
  the website's `/simulator/` page is that, compiled to WebAssembly
  (`cmd/differently-loadsim`, `site/public/sim/worker.js`).
- Interfaces: `internal/dashboard` (the built-in dashboard), `console/` (the
  separate admin app, static or on Node with sign-in), `site/` (the website;
  its docs sync from `docs/**`).
- The install wizard: `differently setup install` (`cmd/differently/install_wizard.go`
  for discovery, plan and deploy, `console_install.go` for its routes,
  `localconsole/install.{html,js,css}` for the page,
  [guide](docs/guides/install-wizard.md)). Its job is to remove blockers, not
  report them: when a cloud is not ready, discovery explains the cloud's own
  reason and offers a step (`install_cluster.go`: enable the GKE API,
  register AKS, install the GKE auth plugin, connect kubectl, create a
  cluster; `install_opensandbox.go`: install OpenSandbox from its charts,
  vendored at a pinned commit in `deploy/opensandbox`), and `differently setup install prepare` runs the same steps from
  the terminal. A new blocker gets a step there, not a message telling people
  to go elsewhere. The server runs only a step discovery offers again for the
  same account and builds every command itself; the browser never sends one.
  Creating cloud resources is billable: tests fake the CLIs, and a live run
  needs the owner's OK. `differently cloud diff` and `apply`
  (`cmd/differently/infra.go`, [guide](docs/guides/infrastructure-file.md))
  read the clusters from `differently.yaml` version 2 (`loadInfra`, through
  `manifest.Load` and `infraFromManifest`) or an older `infrastructure.yaml`,
  one shape for every target. `differently cloud
  render` (`cmd/differently/infra_render.go`) writes those clusters as
  Terraform for every target (`renderGKE`, `renderAKS`, and `renderEKS` in
  `infra_aws.go`), into `~/.differently/cache/<project>/rendered` by
  default. `infra_terraform.go` plans and applies them through
  `internal/tfrun`, the one place that finds and runs the installed `tofu`
  or `terraform` and keeps state in the target's bucket (S3, Cloud Storage,
  or an Azure storage account in the target's resource group). `cloud
  apply` shows the tool's plan and applies it when it changes anything,
  then connects kubectl and installs OpenSandbox; `apply --add-only` runs the create commands
  (`clusterCreateCommands`) instead and only adds, never resizes or deletes
  (it cannot create an EKS cluster, which needs the rendered VPC and roles).
  `differently cloud destroy` (`cloud_destroy.go`) undoes a target through
  `internal/tfrun` (`destroy.go`: the states in the bucket, the empty
  configuration, the bucket's deletion), and `differently remove`
  (`remove.go`) takes a stack away; both print a plan with a review value
  and run only that plan. A change to the shape belongs in
  all of them, and `TestInfraRenderedClustersMatchWhatDiffExpects` checks
  that diff sees a rendered cluster as the file's. Refresh the committed
  examples with `DIFFERENTLY_UPDATE_GOLDEN=1` and run `make infra-validate`
  (needs OpenTofu, for contributors only). The `install-wizard` skill in `.claude/skills` has the recipe.
- The configuration model: `internal/manifest` (`differently.yaml` version 2,
  one file or a folder, loader with file:line errors, fmt, split/join, diff,
  generation of the server config and Helm values) and
  `cmd/differently/config_file.go` (`differently fmt`, `differently config`,
  migrate) ([design](docs/architecture/configuration.md)). A new resource
  or field gets one owner there.
- The setup file: `cmd/differently/apply.go` and `apply_tenancy.go`
  (`differently diff` and `apply`: pools, policies, templates,
  organizations, projects and quotas from `differently.yaml`,
  [guide](docs/guides/setup-file.md)). Its tests run against the real
  control plane in process. A field the admin API learns to change belongs
  in its comparison too, or `apply` will call it something that cannot be
  applied.
- The smallest real setup: `differently up` (`cmd/differently/up.go` for the
  questions, the plan and the flow, `up_server.go` for one server and a
  provider, `up_docker.go` for the Docker host stack, `up_state.go` for
  `~/.differently/up`). It writes each file once and never replaces one, runs
  no billed sandbox without a yes, and refuses plain containers for code
  nobody trusts (`dockerHasOwnKernel` is where a runtime such as gVisor goes
  in). `make up-check-built` proves the Docker path on a Docker host.
- First contact: `install.sh` (tested by `test/install` against a release
  served locally), `differently run` and the dev-mode welcome in `cmd/`,
  [docs/guides/quickstart.md](docs/guides/quickstart.md),
  [docs/explainer.md](docs/explainer.md) and
  [docs/guides/agents.md](docs/guides/agents.md), and
  [skills/differently/SKILL.md](skills/differently/SKILL.md), the same
  guidance as an [Agent Skill](https://agentskills.io/specification) for
  people's own agents (the skills in `.claude/skills` are for contributors).
  The tasks that deploy an application are in
  [docs/guides/agents-applications.md](docs/guides/agents-applications.md),
  so the agents guide stays about sandboxes.
  The site build turns the agents guide into `/agents.txt` and that page
  into `/agents-applications.txt`, serves each
  folder of `skills/` at `/skills/<name>/` after checking its frontmatter
  against the specification, lists the docs in `/llms.txt`, serves every docs
  page as Markdown at its address plus `index.md`, and copies `install.sh`
  (`site/scripts/sync-docs.mjs`). It also fails when one of these pages names
  a `differently` command or flag that the CLI's help does not list
  (`AGENT_PAGES`). A new command or option people choose gets a task in the
  agents guide and a line in the skill. Keep the three commands the same in
  the README, the quickstart, the agents guide, the skill and the landing
  page. What the CLI prints after a command stays in the terminal: a hint,
  a next step and the help's first commands name `differently-server --dev`
  or another command, never `differently console`. The console is a window
  that a person or an agent opens on purpose.
- Concerns people raise: [docs/faq.md](docs/faq.md) and, for images and
  snapshots across providers, [docs/guides/baselines.md](docs/guides/baselines.md)
  (`templates[].images`, `differently templates`, `differently capabilities`).
  An answer there must say where Differently stops, and match the code.
- Applications from a chart: `internal/chart` (the description `stack.yaml`
  and the six checks of [the chart contract](docs/stacks/chart-contract.md)),
  `cmd/differently/chart.go` (`differently chart check`), `examples/stacks`
  (the conforming `notes` chart the tests render with the real Helm, and
  OpenWork's description and its whole setup file). A check added to the
  code goes on the contract page too, with what it cannot see.
  `internal/chart/deploy.go` turns a `stacks` entry and a description into
  what to deploy (`Plan`, `HelmValues`, `SecretData`), `incluster.go` is the
  MySQL or Redis Differently runs for a trial, and `cmd/differently/stacks.go`
  is what `diff` and `apply` do with them: it runs `helm` and `kubectl`
  through `toolRun` and `runInstallCommand`, which the tests replace with a
  fake cluster (`stacks_test.go`). `stack_needs.go` asks `internal/needs` for
  a stack's managed needs (the plan in `diff`, apply, outputs, the password,
  the snapshot before an update) and reads the cluster's network from the
  cloud; its tests replace `toolRunner` with a fake tool and cloud. No secret value may reach a detail line,
  a chart value or an error. `make stacks-check` (`test/stacks/check.sh`,
  the deep checks' `a stack on a kind cluster`) runs the same on a real cluster with the
  chart in `test/stacks/hello`; run it after a change to the deploy path,
  because the fake answers what the code asks and real Helm may not
  ([guide](docs/stacks/deploy.md)).
- Templates: the config file's (`config.Templates`) and those set through
  the API (`internal/server/templates.go`, stored by `internal/store`) are
  one list, `scheduler.Templates`. The config file wins a shared name, and
  the scheduler reads the store at each decision, so no replica caches them.
  A change must never widen where a template runs as a side effect: `PUT`
  merges, the last image is removed only with the template, deleting a pool
  takes it out of stored templates, and a sandbox admitted or placed under a
  template is refused, never booted from the plain name, if the template is
  removed first (`SandboxRecord.TemplateDefined`).
- How to change, prove, re-record, optimise and release:
  [docs/maintaining.md](docs/maintaining.md). `scripts/release-prep.sh
  vX.Y.Z-rc.N` makes a release candidate's prep edits; its `--check`
  (`make release-versions`) fails when the files naming the current release
  disagree.
- Words: [docs/vocabulary.md](docs/vocabulary.md) gives one word for each
  thing and the words not to use. Use its words in docs, help text, API
  descriptions, screens and code names, and define a new term there before
  using it.
  `make vocabulary` checks the docs and screens.
- Docs that must stay truthful: `docs/feature-parity.md`, `docs/roadmap.md`,
  `docs/acceptance-scenarios.md`.

## Rules of thumb

- Fail closed: never widen where work may run as a side effect.
- Never log secrets. Credentials are references (`env:`/`file:`) or values
  sealed by `internal/secrets` and referenced as `secret:`; never return a
  stored value through the API.
- Do not claim verification you did not do. Record what ran, and what is
  left to run, in the plan's matrix and the verification pages, not as
  caveats on first-contact pages.
- Prefer the standard library and existing patterns over new dependencies.
- Prefer a standard to an invention, in words and in integrations: a cloud's
  own API, CLI, identity and deployment format before one of ours, and a
  format people already write before a new one. Say in the PR which standard
  a new integration follows, or why none fits.
- Classify backend failures by what the backend said: one sandbox's failure
  must never mark a shared pool unhealthy.
