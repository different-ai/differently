# Maintaining and improving Differently

A working guide for coding agents and maintainers: where to change what, how
to prove a change at the right cost, how to keep the recorded runtime
behaviour current, and where to look when making Differently faster and
easier to self-host. [AGENTS.md](../AGENTS.md) holds the short rules; this
page holds the reasoning and the commands.

Differently is a control plane. It owns tenancy, keys, quotas, fair queueing,
placement policy, reconciliation, audit and the trust report. It runs no
sandboxes itself: OpenSandbox (the default private runtime), the other
[provider adapters](providers/README.md) and `remote` plugins do, behind the
adapter contract. Most bugs worth
fixing sit where the two meet: what a backend really returns, and what the
control plane does with it.

## Where to change what

| Change | Files | Tests to add or keep green |
|---|---|---|
| Public API (a route, a field, an error) | `pkg/api`, `internal/server`, `api/openapi.yaml`, the SDKs | `internal/server` tests (the OpenAPI test keeps the router and spec in sync); SDK tests |
| Placement, policy, classification | `internal/policy`, `internal/scheduler` | `internal/server/server_test.go` (acceptance scenarios A–L) |
| Slots, the resume queue, preemption, lifecycle limits | `internal/scheduler/capacity.go`, `internal/store` (`HoldsPoolSlot`, `ReclaimSlot`), the model in `internal/capsim` | The capacity tests named in [capacity.md](scheduling/capacity.md); store conformance through both stores; rerun `go run ./cmd/differently-capsim` when a strategy changes |
| Quotas, admission, activation | `internal/store` (memory, Postgres and SQLite; the file driver runs the memory store's code, and the SQLite driver is the Postgres queries in its dialect) | `internal/store/storetest` through every driver, and the acceptance scenarios in `internal/server` on each: `make test-stores` (part of `make verify`) and `make test-postgres` ([store drivers](adapters/stores.md)) |
| Reconciliation and recovery | `internal/scheduler` (`Reconcile`, `retry`) | Server tests using the fake backend; the e2e drift test |
| A backend's behaviour | `internal/adapters/<kind>` | Its fake-server tests; for OpenSandbox also the recordings ([below](#recordings-real-backends-replayed-in-go-test)) |
| A new provider kind | The adapter, then every registration list in [the provider catalog's checklist](providers/README.md#add-a-built-in-adapter) | `TestEveryAdapterKindHasATrustRule`, `TestRegisteredKindsMatchConfig`; its fake-server tests, which run only with `-tags experimental_adapters` (`make experimental`) |
| The adapter contract | `pkg/adapter`, `pkg/adapter/adapterhttp`, `internal/adapters/fake` | `adapterhttp` round-trip tests; [adapter specification](adapters/specification.md) |
| Stored credentials and keys | `internal/secrets`, `internal/server` | [keys-and-providers.md](guides/keys-and-providers.md) lists what is verified |
| Install and operations | `deploy/helm/differently` (values, schema, templates, NOTES), `cmd/differently-server` (`preflight`, `migrate`) | `make helm-lint`; the ci value sets; the deploy guides |
| The stack people install on a Docker host | `deploy/compose/compose.yaml` (both config files are inside it; the site serves it as `/compose.yaml`) and [the guide](deploy/docker.md). The secrets commands are written twice, at the top of the file and in the guide, and must stay identical | `make compose-lint` (in `make verify`) checks the two copies, the image version and that the images and runtime settings match `test/e2e`; `make compose-check-built` and `make compose-check` start it on a Docker host and run a sandbox (CI's `docker host stack` jobs) |
| The OpenWork integration | This repository's API and [docs/guides/openwork.md](guides/openwork.md); the client lives in OpenWork (`packages/sandbox-differently`) | OpenWork's provider tests against a running Differently |
| The built-in dashboard | `internal/dashboard/static` | Load it against `differently-server --dev` |
| The admin console | `console/` ([README](../console/README.md)); `src/lib/providers.ts` follows the dashboard's `kinds` | `npm run typecheck`, `npm run build` and `npm run build:server` (CI's `console` job); its pages against dev mode |
| A newcomer's first minutes | `install.sh`; `differently run` and the dev-mode welcome in `cmd/`; the SDKs' `devserver` modules; [quickstart](guides/quickstart.md), [explainer](explainer.md) and [agents guide](guides/agents.md), which the site also serves as `/agents.txt` and lists in `/llms.txt`, and the [agent skill](../skills/differently/SKILL.md), served as `/skills/differently/SKILL.md` (`site/scripts/sync-docs.mjs`) | `test/install` (the script against a release served locally); the `run` tests in `cmd/differently`; the SDKs' `devserver` tests; `npm run build` in `site/`, which fails when one of these pages names a `differently` command or flag the CLI's help does not list, or the skill breaks the [Agent Skills specification](https://agentskills.io/specification). Then by hand: the three commands with an empty home directory. Keep those commands identical in the README, the quickstart, the agents guide, the skill and the landing page |
| The website | `site/src/pages/index.astro` (landing page), `site/pages-src/features.md`, the sidebar in `site/astro.config.mjs`; every other page syncs from `docs/**` and the READMEs | `npm run build` in `site/` validates every link |
| A page that names the current release | The table of spots in `scripts/release-prep.sh`, which [release prep](#releasing) edits and `make release-versions` checks; rewording a spot's line means changing its pattern | `test/release` (the script in a repository it writes to a temporary folder); `make release-versions` (in `make verify`, and CI's `release versions` job on every PR) |

Docs that must stay truthful with the code: [feature-parity.md](feature-parity.md),
[roadmap.md](roadmap.md), [acceptance-scenarios.md](acceptance-scenarios.md),
the [trust model](security/trust-model.md) and the `limitations()` the trust
report returns.

A verified result is stated in several places: the page that recorded it
(a deploy guide, [test/e2e](../test/e2e/README.md), a provider page), then
the README's status list, the roadmap, feature parity, the website's landing
page and its Features page. Update them in the same PR, so no page still
says "not yet" about something another one reports as run.

## Prove a change at the right cost

Climb only as far as the claim needs. Each rung is slower and more real than
the one before; repeating a rung for reassurance adds nothing.

| Rung | Command | Use it for |
|---|---|---|
| Package tests | `go test ./internal/adapters/opensandbox/` (or the package you changed) | Every change, while iterating |
| CI locally | `make verify` | Before every push: what CI's quick run does, with the race detector on: gofmt, vet, tests with `-race`, the acceptance scenarios on the file and SQLite stores (`make test-stores`), the experimental adapters (`make experimental`: build and vet everything with `-tags experimental_adapters`, and test the packages the tag changes), SDK tests, Helm lint |
| Postgres store | `make test-postgres` (Docker, or `DIFFERENTLY_TEST_POSTGRES_URL` for a database you already run): the conformance suite and the server acceptance scenarios. CI runs it on a PR that changes `internal/store`; for the others it is one of [the deep checks](#the-deep-checks) | Changes in `internal/store`, `internal/server` or `internal/scheduler` |
| Recorded runtimes | part of `go test` (`TestReplayRecordings`) | Any OpenSandbox adapter change: real responses from the Docker and Kubernetes runtimes, no server |
| Live adapter | `OPENSANDBOX_URL=… go test -tags live -run TestLiveOpenSandbox ./internal/adapters/opensandbox/`; for the managed providers `DAYTONA_API_KEY=… go test -tags live -run TestLiveDaytona ./internal/adapters/daytona/` and `FREESTYLE_API_KEY=… go test -tags live -run TestLiveFreestyle ./internal/adapters/freestyle/` (a few small sandboxes, all deleted) | A new OpenSandbox call or version; re-recording; any Daytona or Freestyle adapter change |
| Real stack, local and in CI | `make e2e-prepare e2e-up e2e`; the `end-to-end (docker runtime)` job of [the deep checks](#the-deep-checks) runs the same | Behaviour across the API, scheduler, store and a real OpenSandbox server on the Docker runtime |
| The stack as users install it | `make compose-check-built` (the server image from the checkout) or `make compose-check` (the published image the file names). CI's `docker host stack (built image)` job runs the first on every PR that is not [docs, console or SDK only](#what-ci-runs); the deep checks run both | A change to `deploy/compose/compose.yaml`, to the server's config or start-up, or to the CLI commands [the guide](deploy/docker.md) uses |
| The ingress on a cluster | `make ingress-check` (Docker, kind, helm, kubectl): a kind cluster, `differently cloud ingress`, then a chart reached over HTTP and HTTPS. The deep checks' `ingress on a kind cluster` job runs it | A change to `cmd/differently/install_ingress.go`, or a new Traefik or cert-manager version |
| The S3 gateway of a bucket on Azure | `make bucket-gateway-check` (Docker, curl, openssl): Versity Gateway as Differently runs it, in front of a container in Azurite, through S3 and the Blob API. The deep checks' `bucket gateway against Azurite` job runs it. It cannot see the sign-in as the stack identity | A change to `internal/needs/gateway.go`, `cmd/differently/stack_gateway.go` or `buckets.GatewayImage` |
| Real stack, a real cluster | the e2e suite pointed at an install ([test/e2e](../test/e2e/README.md#run-against-another-deployment)) | Helm, NetworkPolicy, the Kubernetes and Fast Sandbox runtimes, upgrades |

CI's quick run covers the first two rungs without the race detector, the
recorded runtimes and the stack as users install it, on the PRs that can
change them ([what CI runs](#what-ci-runs)). The race detector, Postgres, the
real stack on the Docker runtime and the kind clusters are
[the deep checks](#the-deep-checks), which no merge waits for: start them on
your branch when your change could break one. The live and cluster rungs, and
the e2e suite on the Kubernetes and Fast Sandbox runtimes, need a server and
are run by hand; record what ran,
where and with which versions in
[test/e2e/README.md](../test/e2e/README.md) and
[test/opensandbox/README.md](../test/opensandbox/README.md), and say in the
PR what did not run.

### What CI runs

There are two runs. The quick run (`.github/workflows/ci.yml`) is the only
one a pull request, a release prep PR, the `pre-release` into `main` PR and a
release tag wait for. The deep checks (`.github/workflows/deep.yml`) are
everything slow, and nothing waits for them.

The quick run, when a PR changes Go code:

| Job | What it does | Time on a runner |
|---|---|---|
| `go (tests, packages)` and `go (tests, cli 1 of 4)` to `4 of 4` | every Go test without the race detector, on five runners (`.github/scripts/go-test.sh`) | 3 to 4 minutes each |
| `go (format and vet)` | gofmt, `make vet`, and vet with `-tags experimental_adapters` | 3 minutes |
| `helm chart and compose file` | `make helm-lint compose-lint` | 1½ minutes |
| `docker host stack (built image)` | starts the stack people install with the server image built from the commit and runs one sandbox: the one check that starts Differently | 2½ minutes |
| `console`, `sdk (typescript)`, `sdk (python)` | as before | under a minute |
| `sdk packages` | builds the npm and PyPI packages, installs each into an empty project on the oldest and newest Node.js and Python the SDKs support, and runs a sandbox with it against a dev server (`make sdk-packages`) | 1½ minutes |
| `vocabulary`, `release versions`, `dco sign-off`, `main accepts releases only` | always | seconds |

`./cmd/differently` holds several hundred tests that run one after another:
six minutes on one machine, with the race detector or without, longer than
every other package together. So its tests are dealt out over four runners,
the Nth of every four in the order `go test -list` prints them, which keeps
the parts the same size and makes the four together every test exactly once.
`make test-fast` runs the same tests on one machine.

The times are from the pull request that split the runs (December 10), with
no build cache saved yet: the whole quick run took 4½ minutes there, where
the run before it took 8 to 10½, and the deep checks 9½.

A pull request into `pre-release` runs only the jobs its changed paths need.
The `what changed` job reads the paths (`.github/scripts/changed-paths.sh`,
then `.github/scripts/changes.sh`) and the other jobs start from its answer:

| The PR changes only | It runs |
|---|---|
| `console/` | `console` (typecheck, tests, both builds, the console image), CodeQL for JavaScript |
| `docs/`, `skills/`, Markdown at the root, `site/` | nothing beyond the always-on jobs (`site.yml` builds the site; `site/` also gets CodeQL for JavaScript) |
| the release's version in the files that name it | the same: a release prep PR waits for `release versions`, `vocabulary` and `dco sign-off`, about half a minute |
| `sdk/typescript/` or `sdk/python/` | that SDK's job, `sdk packages`, CodeQL for its language |
| `cmd/differently/localconsole/`, `docs/guides/setup-file.md` | the Go tests and `go (format and vet)`: the local console is embedded in the CLI, and the guide's example is a test input |
| anything else | the whole quick run |
| `internal/store/` | the whole quick run and `postgres conformance and acceptance` |
| `build/` | the whole quick run and `container image (server)` and `(cli)` |

The release prep PR changes the Compose file, the chart and `install.sh`,
which would ask for everything. `changed-paths.sh` leaves a file of
`scripts/release-prep.sh --files` out when the chart's `appVersion` moved and
the file differs in nothing but that version; any other edit in it, another
image's tag included, keeps the path.

A path the scripts do not name runs the whole quick run, so a new folder is
checked until someone narrows it there. Pushes to `pre-release` and `main`,
merge queues and PRs into `main` run the whole quick run, so a PR that
skipped a job meets it on the commit its merge makes. CodeQL follows the same
rule per language; the weekly run and PRs into `main`, whose ruleset requires
the results, analyse every language.

The `approve when CI passes` job waits for the quick run only. It counts a
skipped job as passed, but not a failed or skipped `what changed`, which
would otherwise skip everything. `main`'s ruleset asks for that approval,
for code scanning and code quality results, signed commits and resolved
conversations. It names no status check, so no job's name is a setting
there.

Each Go job restores a build cache for its kind of job
(`.github/actions/go`): a push to a branch saves one for its commit, a pull
request reads its base branch's and a tag reads `main`'s. `setup-go`'s own
cache had one key for every job, written by whichever ended first.

When you add a job, put a slow one in `deep.yml` and its `report` job's
`needs`. A quick one goes in `ci.yml`, gated on `needs.changes.outputs.full`
unless you know which paths it covers, and in the approve job's `needs`.
When you move files, check the scripts' rules still name them.

### The deep checks

`deep.yml` runs what the quick run leaves out:

| Job | Time on a runner |
|---|---|
| `go tests with the race detector` (`make test test-stores`) | 9 minutes |
| `go (experimental adapters and cross-build)` (`make experimental build-linux`) | 7 minutes |
| `postgres conformance and acceptance` | 3 minutes |
| `end-to-end (docker runtime)` | 4½ minutes |
| `a stack on a kind cluster`, `ingress on a kind cluster`, `sandboxes on a kind cluster` | 4 to 5½ minutes each |
| `docker host stack`, with the built and the published image | 2½ minutes and 1 |
| `rendered infrastructure modules`, `bucket gateway against Azurite`, `container image (server)` and `(cli)` | ½ to 3½ minutes each |

One command starts it, for a branch or a tag that holds `deep.yml`:

```bash
make deep
```

```bash
gh workflow run deep.yml --ref v0.1.0-rc.12
```

`make deep` is `gh workflow run deep.yml --ref pre-release`; `make deep
REF=fix/my-change` checks a branch. It also runs by itself:

- each night on `pre-release`, unless the tip already passed;
- after each push to `main`, which is a release.

The result is the `deep checks` status on the commit it checked, green or
red in the commit list and on a pull request of that commit. A nightly or
`main` run that fails opens the issue `Deep checks fail on <branch>` with
the failed jobs, or adds a comment to the open one, and the next run that
passes closes it. A run you start fails in front of you and opens no issue.
GitHub starts a schedule and `gh workflow run` only for a workflow that is
on `main`, so both begin with the first release that carries `deep.yml`
there.

What moved from "before the merge" to "the night after, or when you ask":

- a data race, and a test that fails only with the race detector's timing;
- a test of the experimental adapters (they are still compiled and vetted
  on every PR), and a build that fails on arm64 only;
- Postgres behaviour, for a change outside `internal/store`: a change in
  `internal/server` or `internal/scheduler` that only Postgres refuses;
- the real stack end to end, `differently apply` on a cluster, the ingress
  and a private pool on kind, the bucket gateway, the rendered Terraform
  against its providers, and the image builds for a change outside `build/`;
- the stack started with the published image.

So start the deep checks on your branch before you merge a change to the
scheduler, the store, the server's start-up, the deploy path of stacks or
anything a cluster runs, and say in the PR that they ran. A release
candidate for someone to try does not wait for them; before a release that
is to be accepted, look at the `deep checks` status of the commit you tag.

On macOS, run Docker stacks from a checkout under your home folder: Colima
shares only `$HOME` with its VM, so bind mounts from `/tmp` fail.

On a cluster, a Fast Sandbox pause or snapshot of a desktop takes minutes,
so the suite there takes much longer than the Docker stack. Point
`DIFFERENTLY_E2E_METRICS_URL` at the scheduler leader's pod rather than the
Service: with several replicas only the leader counts transitions.

## Recordings: real backends, replayed in go test

`internal/adapters/opensandbox/testdata/recordings/*.json` are real
exchanges between the adapter and OpenSandbox, one file per runtime.
`TestReplayRecordings` serves them back and runs the shared `scenario` in
`recording_test.go`, which asserts what Differently should do with each
response, including failures (an image that cannot be pulled, a pause the
Kubernetes runtime never starts, a sandbox being deleted).

- **Re-record** after an OpenSandbox upgrade, when the adapter makes a new
  call, or when a runtime's behaviour is in doubt: run the live test with
  `OPENSANDBOX_RECORD=<runtime>-<version>` (and `OPENSANDBOX_RUNTIME=kubernetes`
  for that runtime). Commands are in
  [test/opensandbox/README.md](../test/opensandbox/README.md).
- **Before committing a recording**, check that it holds no API key or token
  (the recorder replaces the key and the server address, but look), that it
  passes the replay, and that its size stays modest (tens of kilobytes).
- **Add a scenario step** when you fix a behaviour a real backend showed:
  give it a `step(...)` name, run it live on each runtime, and assert the
  per-runtime outcome. Then revert your fix and check that the replay fails;
  a replay that still passes without the fix does not protect it.
- **Replay matching** is per step, method and path; within a step a repeated
  request gets the next recorded response, then the last one again, so
  polling counts may differ from the recording. Fixed IDs
  (`sbx_rec_main`, `inst_rec`) keep paths stable.

The Daytona and Freestyle adapters have live tests but no recordings yet:
their fake servers were changed by hand to match what the live APIs did
([POC 7](proof-of-concepts.md#poc-7-external-provider-live-account-verification)).
Recording them the same way is
[E2.3](backlog.md#e2-external-adapters-on-live-accounts).

## Changing the adapter contract

The contract is what lets operators swap backends without application
changes, so change it deliberately:

- Error codes drive the scheduler: `insufficient_capacity` requeues without
  counting an attempt, `sandbox_failed` retries without marking the pool
  unhealthy, `invalid_request` fails at once, `provider_unavailable` marks the
  pool unhealthy. A wrong code moves other tenants' work, so classify by what
  the backend actually said (its status and its own error code, kept in
  `Details["providerCode"]` by `internal/adapters/httpx`). The table is in the
  [adapter specification](adapters/specification.md#5-error-codes).
- A new optional interface needs: the interface in `pkg/adapter`, a feature
  name, the fake, both sides of `adapterhttp`, the specification, and a
  round-trip test.
- Features are advertised only when they work on the pool's runtime. If a
  runtime accepts an operation it cannot perform, detect it and return
  `unsupported_operation` quickly rather than timing out.

## Making it faster and easier to self-host

Measure before optimising. The code-reading hot spots are in
[reliability-and-performance.md §3](reliability-and-performance.md#3-hot-spots-found-by-reading-the-code)
and the benchmarks to run in §4. Metrics are on the separate metrics port
(`metrics.listen`); start there, then reproduce with the e2e stack before
changing code.

Candidates, roughly by expected payoff for a self-hosted install:

1. **Quota tally** reads every live sandbox of an organization per
   admission ([E5.4](backlog.md#e5-postgres-in-ci-failover-and-scale)). An aggregate
   kept in the same transaction removes the linear cost.
2. **Provisioning concurrency** is unbounded: one goroutine per
   provisioning sandbox. A per-pool limit protects OpenSandbox and providers
   from bursts.
3. **OpenSandbox create** lists by metadata, creates, then polls state and
   `execd`; on the Kubernetes runtime the server itself blocks up to 60 s for
   the pod. Fewer round trips and an earlier `execd` check shorten time to
   running.
4. **Pool refresh** probes every pool from every replica every 5 s, and the
   OpenSandbox and Daytona probes list sandboxes. A cheaper probe, or probing
   from the leader only, scales better with replicas.
5. **Synchronous exec output** is unbounded in memory
   ([E0.35](backlog.md#e0-correctness-and-security-fixes-from-the-code-review)).
6. **Reconcile cost** grows with live sandboxes per pool (paged lists every
   interval).

For each: write the benchmark or the failing test first, keep behaviour and
audit records identical, and record the before and after numbers in the PR.

Self-hosting checklist for any change an operator will feel:

- Helm: values, `values.schema.json` (the server's parser is strict), NOTES,
  and the ci value sets; defaults must work with OpenSandbox's own chart
  (namespace `opensandbox-system`, port 80).
- `differently-server preflight` catches the new misconfiguration with a
  clear message.
- Upgrades: forward-only migrations in `internal/store/postgres/migrations`;
  removed settings fail validation with a message that names the
  replacement.
- No new egress, telemetry or phone-home path; the
  [air-gapped guide](deploy/air-gapped.md) still holds.
- The deploy guides and the support matrix say what is verified and what is
  not.

## Traps already hit

| Symptom | Cause | Fix |
|---|---|---|
| A bind mount fails under Colima | Colima shares only `$HOME` | Run stacks from a checkout under `$HOME` |
| Helm: "control characters are not allowed"; migrate: `._0001_init.sql` | macOS `tar` added AppleDouble `._*` files, which Helm reads and `go:embed` embeds | `COPYFILE_DISABLE=1 tar …`, or delete `._*` before building |
| `docker build` fails on `$BUILDPLATFORM` on Ubuntu | Ubuntu's `docker.io` has no BuildKit | Install `docker-buildx` |
| OpenSandbox's `base` chart will not install | The namespaces were created first | Let `base` create `opensandbox-system` and `opensandbox-dataplane` |
| OpenSandbox images pull slowly or not at all | Its charts default to a registry in mainland China | Use `docker.io/opensandbox/*:release-1.2.0` |
| Create answers 504 `POD_READY_TIMEOUT` | The pod was not ready within 60 s (slow first pull, or a missing image); OpenSandbox then deletes the sandbox | Pre-pull large images; Differently retries it as `sandbox_failed` |
| Pause hangs, snapshots fail `RegistryNotConfigured` | The Kubernetes runtime needs `controller.snapshot.registry` | Configure the registry, or leave both out of the pool's `features` |
| stderr arrives before earlier stdout | `execd` reads the two pipes separately | Compare each stream on its own |
| `docker pull ghcr.io/different-ai/...` says `denied` on one machine only | A stale `ghcr.io` login in `~/.docker/config.json` | `docker logout ghcr.io`; release images are public, tagged without a leading `v` |
| Times inside a Fast Sandbox microVM are hours or days behind | The guest clock starts at the time its template or checkpoint was written | The adapter sets it after create and resume; keep that step when changing the adapter |
| A Fast Sandbox resume sometimes takes about two minutes | Its image cache GC deleted the checkpoint: a fastlet log shows `sandbox parked for async image delivery`, and earlier `image cache GC removed` with that cache key | Run the fastlet with [fast-sandbox-shared-image-cache.patch](research/fast-sandbox-shared-image-cache.patch), and carry the patch through Fast Sandbox upgrades until upstream has it |
| A fastlet image change never rolls out on one KVM node | The planned upgrade adds a surge pod first, which does not fit, so it stays `Pending` while the old fastlets keep serving | With every sandbox paused, delete the old fastlet pods one at a time. Never delete one that has a VM: the VM dies with its fastlet |
| A Fast Sandbox pause or snapshot times out | A 4 GiB desktop's checkpoint takes about three minutes, longer than the general ready timeout, and five or more once a burstable state-root disk runs out of credits | The pool's `checkpointTimeoutSeconds` (default 900); [shortening pauses](guides/opensandbox-pools.md#shortening-pauses) |
| Fast Sandbox template builds fail when they report their result | The build pods cannot reach the Kubernetes API (6443) or the source registry | Allow both in the sandbox network policy ([azure-vms.md](deploy/azure-vms.md)) |
| A client shows a date of 31 December, year 1 | The API sends Go's zero time (`0001-01-01T00:00:00Z`) for a time never set | Treat it as unset, as `isSet` in `console/src/lib/ui.ts` does |
| In `console/`, `npm run dev` answers 404 for `/v1/...` | Astro's `trailingSlash: 'always'` rejects paths without a slash before any Vite middleware runs | Leave `trailingSlash` unset in `console/astro.config.mjs` |
| A PR shows no CI run at all | GitHub runs no `pull_request` workflows while a PR has merge conflicts | Merge `pre-release` in, resolve, push |
| CodeQL reports `go/allocation-size-overflow` | `make([]byte, n+len(msg))` with an unbounded length | Check the size against a limit before allocating |
| Most CI jobs on a PR show as skipped | The PR changes only paths `.github/scripts/changes.sh` narrows ([what CI runs](#what-ci-runs)) | Nothing; the push to `pre-release` runs them. A job that should run for those paths belongs in the script's rules |
| `gh pr merge --auto` on a `pre-release` PR fails with "unstable status" | `pre-release` has no required checks, so there is nothing for auto-merge to wait for | Check the CI run, then merge |

## Releasing

[CONTRIBUTING.md](../CONTRIBUTING.md#releases) has the steps. In short:
feature PRs target `pre-release`; CI's `approve when CI passes` job gives the
approval `main` needs once every job of the quick run is green
([what CI runs](#what-ci-runs)); a release is a squash-merged
`pre-release` → `main` PR followed by a `vX.Y.Z` tag on `main`, which builds
the binaries, the Helm chart and the images (`ghcr.io/different-ai/differently-{server,cli}:X.Y.Z`);
`sync-pre-release` merges `main` back.

What a release waits for, and what it does not:

- The prep PR waits for `release versions`, `vocabulary` and `dco sign-off`:
  about half a minute. Before December 10 it waited for the whole run, ten
  minutes, because it edits the Compose file, the chart and `install.sh`.
- The tag starts `release.yml`. Its `verify` jobs are the quick run again,
  on seven runners side by side, because a tag can be pushed on any commit.
  The four archives build beside them, one platform on each runner, and
  publish nothing; `binaries` signs and releases them once `verify` and
  `sdk packages` passed,
  while the seven images build and push. On the
  pull request that made this change, the checks took 3½ minutes and the
  builds 2, where `verify` and then `binaries` took 12½ and 7 for
  `v0.1.0-rc.10`. The images take 4½ as before, so a release is about nine
  minutes where that one took twenty. The signing and publishing steps
  have not run in this shape before the first tag after the change.
- The `pre-release` into `main` PR waits for the quick run and for CodeQL on
  every language.
- None of them waits for [the deep checks](#the-deep-checks). They run on
  `pre-release` each night and on `main` after the merge; start them on the
  commit yourself (`make deep`) before a release that must not carry a race,
  a Postgres or a cluster failure, and read the `deep checks` status of the
  commit before you tag it.

### Publishing the SDKs

Every release builds the TypeScript and Python SDKs' packages, installs each
into an empty project and runs a sandbox with it (`release.yml`'s
`sdk packages` job), and attaches them to the GitHub release:

| | npm | PyPI |
|---|---|---|
| Package | [`@differently/sdk`](https://www.npmjs.com/package/@differently/sdk) | [`differently-sdk`](https://pypi.org/project/differently-sdk/), imported as `differently` |
| Version of `v0.1.0-rc.13` | `0.1.0-rc.13` | `0.1.0rc13` |
| What a plain install takes | the dist-tag `latest` | the newest stable version, or the newest candidate while there is no stable one |
| Job, environment, switch | `npm`, `npm`, `PUBLISH_NPM` | `pypi`, `pypi`, `PUBLISH_PYPI` |

**Nothing is published yet.** On December 21, 2026 neither package existed on
its registry, npm had no scope `@differently`, and this repository had
neither the environments nor the variables below. A publish job runs only when its switch, a repository variable, is `true`.
Until then it is skipped, and the release is complete without it. No job
waits for the publish jobs, so one that fails turns the release's run red
after the release is out. "Re-run failed jobs" tries it again. A version the
registry already has is left as it is.

**Versions.** The SDKs carry the release's version, which
`scripts/release-prep.sh` sets in `package.json`, the lockfile, `http.ts` and
`_version.py`. `make release-versions` checks it, and the `sdk packages` job
stops a release whose tag names another one.

**npm dist-tags.** `scripts/publish-npm.mjs` publishes a version with a
prerelease part under `next` and any other under `latest`. People name
`@next` or an exact version until `v0.1.0`. Expect one exception: npm wants
every package to have a `latest`, so the first version ever published is
likely to get it as well as `next`. Later candidates do not move it, and
`v0.1.0` does. By hand, npm 11 refuses a candidate without `--tag`; do not
put `tag` in `publishConfig`, which turns that refusal off and still
publishes under `latest` (seen in a dry run of npm 11.17).

**Signing in.** Both jobs use trusted publishing: the registry accepts the
OIDC identity of `release.yml` in one GitHub environment, so no token is
stored, and it records the build's provenance. The registries match the
workflow's file name and the environment's name, so renaming either means
changing it there.

**The first publish** needs the owner of the registry accounts. PyPI can
create a project from its first trusted publish. npm cannot: a package must
exist before a trusted publisher can be added, so its first version is
published by hand. In this order:

1. On GitHub, create the environments `npm` and `pypi` (Settings →
   Environments). In each, allow deployments only from tags matching `v*`.
   Add yourself as a required reviewer to approve every publish by hand.
2. On npm, create the organization `differently`, which owns the
   `@differently` scope, with two-factor authentication on the account. If
   npm refuses the name, stop: the package needs another one.
3. On PyPI, with two-factor authentication on the account, open Publishing
   in the account's sidebar and add a pending publisher for GitHub: project
   `differently-sdk`, owner `different-ai`, repository `differently`,
   workflow `release.yml`, environment `pypi`. It does not reserve the name.
4. On GitHub, set the repository variable `PUBLISH_PYPI` to `true` (Settings →
   Secrets and variables → Actions → Variables).
5. Cut the next release candidate. Its `pypi` job creates the project and
   publishes the first version.
6. Publish that same candidate to npm by hand, from the file the release
   holds. For `v0.1.0-rc.13`:

   ```bash
   gh release download v0.1.0-rc.13 --repo different-ai/differently --pattern 'differently-sdk-*.tgz'
   gh attestation verify differently-sdk-0.1.0-rc.13.tgz --repo different-ai/differently
   npm login
   npm publish ./differently-sdk-0.1.0-rc.13.tgz --access public --tag next
   npm dist-tag ls @differently/sdk
   ```

   This version has no provenance on npm; the later ones do.
7. **On the day you tag the candidate after that one**, add the trusted
   publisher in the npm package's settings: organization `different-ai`,
   repository `differently`, workflow `release.yml`, environment `npm`, and
   allow `npm publish`, which is off by default. npm drops a trusted
   publisher that has not published within two days. Then set `PUBLISH_NPM`
   to `true`.
8. Once that candidate is on npm, choose "Require two-factor authentication
   and disallow tokens" in the package's publishing access.

From then on a tag publishes both packages.

**Switching the docs.** The pages install the SDKs from the repository until
both packages exist. Then, in one PR, with the current release for
`0.1.0-rc.13`:

| Where | What changes |
|---|---|
| `sdk/typescript/README.md`, Install | `npm install @differently/sdk@0.1.0-rc.13`; the repository install becomes the way to try unreleased changes; the paragraph that says npm finds nothing goes |
| `sdk/python/README.md`, Install | `python -m pip install differently-sdk==0.1.0-rc.13` (pip reads it as `0.1.0rc13`); likewise |
| `docs/guides/agents.md`, Task B | the same two commands in place of the clone and the `git+https` install |
| `docs/guides/quickstart.md`, after the SDK examples | "Install them with `npm install @differently/sdk@next` or `pip install differently-sdk`." in place of "The SDKs are not on npm or PyPI yet" |
| `site/src/pages/index.astro`, the note under the example | the same sentence, with the links to the two SDK pages kept |
| `README.md`, "From your code" | it does not say how to install the SDKs today: add the quickstart's sentence |
| `docs/guides/project-client.md` | the `pip install ./sdk/python` step |
| `scripts/release-prep.sh` | spots for the exact versions above in place of `--branch v@V@` and `differently\.git@v@V@#` where those lines are gone |
| this section | "Nothing is published yet" and the first publish |

### What the releases so far have shown

- Alpha and RC tags are signed annotated tags on `pre-release`
  (`git tag -s vX.Y.Z-alpha.N -m vX.Y.Z-alpha.N <merge commit>`); the release
  workflow takes every version from the tag. `checksums.txt` covers the
  binary archives, not the chart.
- A release candidate starts with a prep PR. On a branch from
  `origin/pre-release` such as `chore/release-vX.Y.Z-rc.N`, with the tags
  fetched, run `scripts/release-prep.sh vX.Y.Z-rc.N`. It refuses on a
  working tree that is not clean, on a branch that does not hold the tip of
  `pre-release` (it fetches it from `origin` first) and on a version that is
  not the one after the current release, then:
  - replaces the current version at each spot its table names in the 18
    files that name it (`scripts/release-prep.sh --files`): the chart's
    `appVersion` (the image tag a checkout install pulls), the image in
    `deploy/compose/compose.yaml`, the install guides, `install.sh`'s
    examples, the SDKs' versions and READMEs, the agents guide and the website's pages.
    Nothing else changes, so a line about a past release keeps it, and test
    fixtures and example messages in `cmd/` and `internal/` keep theirs;
  - adds the release's heading under Unreleased in `CHANGELOG.md`. Each
    PR adds its own `### Added` or `### Fixed` there and merges keep both
    sides, so first a heading repeated under Unreleased becomes one, with
    every entry in the order it had;
  - adds an intro line and a `## vX.Y.Z-rc.N preparation` section to the
    readiness page, listing the commits merged since the previous tag, with
    `TODO(release-prep)` where you write what the candidate is for, what was
    verified and what was not.

  It lists the lines of those files that still name the previous release:
  right for a past release, but a line that should name the current one
  needs a spot in the table. `make release-versions`, and CI's `release
  versions` job on every PR, fail while a spot names another version than
  the chart's `appVersion` or matches no line (a page was reworded), and
  while the readiness page still says `TODO(release-prep)`. The deep checks'
  published-image job skips itself, with a notice, until the tag is pushed.
- Pages keeps the previous install guide while the release the files name
  is unpublished, and the site run that merging the prep PR starts finishes
  before the tag's release is out. The release workflow's last job, `site`,
  runs `site.yml` on `pre-release` once the archives and images are
  published, so the site names the new release without anyone running it.
  If that job fails, run `gh workflow run site.yml --ref pre-release`.
- GitHub lists the releases of one day by name, not by the time they were
  published. On the day `v0.1.0-rc.9` and `v0.1.0-rc.10` both came out, the
  list put rc.9 first, and `install.sh`, which took the first one listed,
  installed rc.9 until it was changed to take the highest version
  (`test/install` holds the order GitHub gave).
- Nothing moved the Homebrew formula after a release, so
  `brew install different-ai/tap/differently` installed `v0.1.0-rc.1` of
  December 1 while the releases reached `v0.1.0-rc.10`.
  [different-ai/homebrew-tap#6](https://github.com/different-ai/homebrew-tap/pull/6),
  merged on December 10, gives the tap two workflows, so that it follows a
  release without anyone remembering it. It also moved the formula to
  `v0.1.0-rc.11`.

  The tap's `update` workflow runs every hour. It takes the highest
  version among the releases, with `install.sh`'s ordering. When the
  formula names an older one, it writes the tag and the four checksums of
  that release's `checksums.txt` into `Formula/differently.rb` and opens a
  pull request from the tap's branch `update/differently`. The tap's
  `check` workflow installs that formula on macOS and Linux and runs
  `brew test`, `brew style` and `brew audit --strict`. After the merge the
  `update` workflow ran once on the tap's `main` and changed nothing,
  because the formula already named the highest release. It has not yet
  opened a pull request against `main`.

  The tap's `main` is under the same ruleset as this repository's. It
  needs one approving review, from someone who neither opened the pull
  request nor pushed to it last. The check gives that review to a pull
  request that only moves the formula to a newer release. GitHub lets
  nobody approve their own pull request, and the workflow's own token
  opens the update. So a person approves and merges each update, until an
  organization owner sets up the updater app that the tap's README
  describes. With the app, the app opens the update, the check approves it
  and the workflow merges it. No app is set up, so that has not run.

  The check gives no review to a pull request that changes anything else,
  the tap's workflows included. That one needs a person's review, or the
  owner's word that it may merge without one. #6 was such a pull request,
  and the owner gave that word. A workflow on a branch of its own, deleted
  after one run, then approved #6 once it had confirmed that every check on
  the pull request's last commit had passed. That is the approval
  `approve when CI passes` gives a pull request here.

  The workflow finds a release within the hour. A job at the end of
  `release.yml` could start it at once, the way the `site` job starts
  `site.yml`, but this repository's token cannot reach another repository.
  The job would need the token of a GitHub App installed on the tap with
  read and write on Actions, and that app's private key as a secret here.
  It is not added, because the owner decides whether to store that key.
- After a release, run both install commands on a clean machine and read
  the version each prints. A fresh `homebrew/brew` container is a clean
  machine for the second.

  ```bash
  curl -fsSL https://different-ai.github.io/differently/install.sh | sh
  ```

  ```bash
  brew install different-ai/tap/differently
  ```

  When Homebrew still installs the release before, look in the tap for an
  open pull request from `update/differently`. It waits for a review, or
  its check failed. When there is none, look at the tap's Actions tab.
  GitHub turns a schedule off in a public repository after 60 days without
  activity there. Enable the `update` workflow again and run it.
- The website publishes from `pre-release`, so a page can describe a command
  before any release has it, while `install.sh` still installs the latest
  release. Such a page carries a version note saying what to type with that
  release, under a comment that starts `Remove this note in the release that
  ships`. The release prep PR removes every such note
  (`scripts/release-prep.sh` lists them; `git grep "Remove this note"` must
  find none afterwards) and updates `install.sh`'s examples; the comment is
  stripped from `/agents.txt` and the Markdown pages.
- `main` follows `pre-release` through a PR titled
  `chore: merge pre-release into main`. Its auto-merge can stay `BLOCKED`
  with every check green and the CI approval present. Merge it with the
  GraphQL `mergePullRequest` mutation, pinned to the head CI checked
  (`expectedHeadOid`), then confirm in
  `GET /repos/different-ai/differently/rulesets/rule-suites?ref=refs/heads/main`
  that every rule passed. A rule that did not pass means the merge used a
  bypass: say so in the PR and fix the cause.
- `main`'s ruleset refuses that PR while code scanning holds an open alert
  of high severity or above in the code it brings. A PR into `pre-release`
  does not wait for code scanning, so alerts gather there unseen. On
  December 10 the PR into `main` met 17 of them, from three weeks of work.
  Read them before you open it:

  ```bash
  gh api "repos/different-ai/differently/code-scanning/alerts?ref=refs/heads/pre-release&state=open" \
    --jq '.[] | "\(.number) \(.rule.security_severity_level) \(.rule.id) \(.most_recent_instance.location.path)"'
  ```

  Fix in code what code can fix. An alert about something the design
  intends, such as the local console opening the folder a person types, is
  the owner's to dismiss, with the reason written on the alert.

  `main` also requires every conversation on the PR to be resolved, and
  the scanner opens one for each alert, medium ones included. A fixed or
  dismissed alert resolves its own conversation. One left open on purpose
  needs a reply that says why, then a resolve. On December 10 two medium
  alerts, about the cookie `Secure` flag on the local console, held the
  merge that way.
- A PR that adds a command and puts it in a guide adds the version note in
  the same PR. `differently console show` reached the agents guide and the
  skill without one, so they told agents to run a command that
  `v0.1.0-rc.10`, the newest release, did not have.
- A ruleset stops `pre-release` from being deleted when a release PR merges
  (the repository deletes merged head branches). If it is ever gone,
  recreate it at the release PR's head and rerun `sync-pre-release`.
