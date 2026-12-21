# Roadmap

> **The priority now is the first stable release.** [The plan for
> v0.1.0](release/stable-plan.md) has the direction, the matrix of what runs
> on AWS, Google Cloud and Azure before the tag, and the checklist in order.
> The phases below are the sandbox work that led here.

| | |
|---|---|
| Status date | 2026-10-29 |
| Evidence rule | **Done** means implemented and covered by automated tests, most of which run in-process with fakes. **Validated** means run against real infrastructure or live accounts: so far the `opensandbox` adapter on OpenSandbox's Docker, Kubernetes and Fast Sandbox runtimes, `agent-sandbox` on kind, Daytona and Freestyle on live accounts, and `groundbox` on Groundbox's API (run by a Groundbox maintainer). The default build holds only the validated `opensandbox`, `daytona` and `freestyle` adapters (plus `remote` and `devhost`); the other 14 are experimental and need the `experimental_adapters` build tag ([provider catalog](providers/README.md#what-the-server-contains)). |
| Detail | Tasks and acceptance criteria in [backlog.md](backlog.md); experiments in [proof-of-concepts.md](proof-of-concepts.md) |
| Runtime change | Differently's own Firecracker node agent was removed; OpenSandbox is the default private runtime. |

Legend: ✅ done (tested in-process) · ✅ live: also run against a real backend · 🧪 implemented against published specs, fake servers only · 🟡 partial · 📋 planned · ⛔ obsolete

```mermaid
flowchart LR
  P0["Phase 0<br/>Foundations<br/>✅"] --> P1["Phase 1<br/>Private runtime<br/>✅ OpenSandbox, three runtimes live"]
  P0 --> P2["Phase 2<br/>Hybrid placement and<br/>external providers<br/>🟡 Daytona and Freestyle live"]
  P1 --> P3["Phase 3<br/>Solidification<br/>🟡 in progress"]
  P2 --> P3
  P3 --> P4["Phase 4<br/>Scale and ecosystem<br/>📋"]
```

Differently's deliverables are the parts above the runtime: one
vendor-neutral API, tenancy and scoped keys, quotas and fair queueing,
policy-gated placement across providers, the adapter contract and plugin
protocol, the tamper-evident audit chain, placement explanations and the
trust report. Running sandboxes is the backends' job.

## Phase 0: Foundations

**Goal.** A vendor-neutral API and a control plane that enforces tenancy,
quota and placement policy, runnable on a laptop.

| Item | Status | Where / notes |
|---|---|---|
| `/v1` API, error codes, OpenAPI 3.1 document | ✅ | `pkg/api`, `api/openapi.yaml`; `TestOpenAPICoversRoutes` |
| API keys, scopes, tenancy, no-escalation grants | ✅ | `internal/auth`; `TestScopedKeyIsolation` |
| Organizations, projects, quotas, fair queueing | ✅ | `internal/store`; store conformance suite |
| Placement policy engine (filter, rank, fail-closed external) | ✅ | `internal/policy` |
| Scheduler, retries, reconciler | ✅ | `internal/scheduler` (no package-level tests; covered by server tests) |
| Memory store | ✅ | `internal/store/memory.go` |
| Store drivers; file and SQLite stores (one server, no database) | ✅ | `internal/store` (`store.Register`), `internal/store/file`, `internal/store/sqlite`; the conformance suite and the server acceptance scenarios on each (`make test-stores`); a process killed while writing keeps what it acknowledged. Not run: a power cut, a full disk, network filesystems, load ([store drivers](adapters/stores.md)) |
| Postgres store, migrations, advisory-lock leadership | 🟡 | Implemented; the conformance suite and the server acceptance scenarios need `DIFFERENTLY_TEST_POSTGRES_URL` and run in the CI `postgres conformance and acceptance` job; multi-replica failover not yet run ([E5](backlog.md#e5-postgres-in-ci-failover-and-scale)) |
| CI and release workflows | 🟡 | `.github/workflows/ci.yml`, `release.yml`; encode the branch model |
| Tamper-evident audit chain, verify endpoint, JSON-lines mirror | ✅ | `internal/audit`, `internal/auditlog` |
| Dev mode with `devhost` pool | ✅ | `differently-server --dev` |
| CLI, dashboard, admin console | ✅ | `cmd/differently`, `internal/dashboard`, `console/` |
| Local console and discovery from the CLI | 🟡 | `differently console`, `differently discover`; tested in process, run on macOS. The console opens in a window with a browser profile of its own, and `differently console show` [moves it to a screen and highlights one thing](guides/local-console.md#show-a-screen-from-the-terminal) for an agent; run on macOS with Chrome, not on Linux or Windows. The page reads, and applies the setup file; discovery has not run against a real cluster |
| The setup in a file | ✅ live (one stack) | `differently diff` and `differently apply` with `differently.yaml`: pools, policies, templates, organizations, projects and quotas ([guide](guides/setup-file.md)); tested against the real control plane in one process, and on 2026-11-27 the released CLI applied a file to the released Docker host stack, where a sandbox ran from the applied template in the applied project. The [GitHub Actions kit](../deploy/github-actions/README.md) reads the file offline on pull requests and applies it after the Helm rollout; its acceptance job applies a file twice on a disposable cluster. Not run with an external provider's pool or on Postgres; API keys and stored secrets are not in the file |
| An application from its Helm chart | 🟡 run on Google Cloud | `stacks` in the setup file: `differently apply` [deploys a chart](stacks/deploy.md) that meets [the chart contract](stacks/chart-contract.md) with Helm, writes its Secret, runs its migration before the services change, and gives it a database: MySQL or Redis in a container (the `evaluation` profile), one you already run, or the cloud's own service created with Terraform (MySQL, PostgreSQL and Redis on AWS, Google Cloud and Azure), with a snapshot before each update. A stack's bucket is handed to the application as S3 credentials on every cloud: a private bucket on AWS (Amazon S3, an IAM user's key) or Google Cloud (Cloud Storage, an HMAC key of the stack's service account), an existing S3-compatible bucket, or a gateway in its cluster for trying it out; the key is made at apply and kept in the stack's Secret only. Each stack has one identity on its cloud that its buckets are granted to, federated to the application's service account when the chart names one (EKS Pod Identity, Workload Identity Federation for GKE). On Azure a managed bucket is a storage account that takes no key, served over S3 by Versity Gateway, which Differently runs in the stack's namespace as its own service account, federated to the stack identity; its files pass `validate` and the gateway runs against Azurite (`make bucket-gateway-check`), not against a real account. Checked on a real cluster by `make stacks-check` in CI with a test chart of public images: install, repeat, a changed value, an update, a failed migration with the old version still serving, a refused update. The cloud path is tested against fakes of the tool and the cloud CLI, and ran once in a real account: on 2026-12-04 `differently apply` created Cloud SQL for MySQL and Memorystore for Valkey on Google Cloud and deployed OpenWork 0.18.76 from its published chart on a GKE cluster ([the run](stacks/verification.md#run-on-google-cloud-december-4-2026)). On 2026-12-09 (Los Angeles) OpenWork 0.18.79 ran there on Cloud SQL and Memorystore, and 0.18.78 updated to 0.18.79 through OpenWork's signed feed ([the run](stacks/verification.md#run-on-google-cloud-december-9-2026)). The same evening a test chart's stack got a managed Cloud Storage bucket and its HMAC key, and its in-cluster updater took updates as its Google identity through Workload Identity ([the run](stacks/verification.md#run-on-kind-updates-and-limited-access-december-9-2026)). Nothing has run on AWS or Azure. OpenWork's own chart met all six items of the contract on 2026-12-02 once given a description ([what was found](../examples/stacks/openwork/README.md)). An application that starts sandboxes gets a project and one key on the installation that deploys it (a `sandboxes` need), and a chart may read several Secrets; both are checked by `make stacks-check`, where the key written into the cluster started a sandbox on the development pool, and both ran with OpenWork's runner in the run of 2026-12-04. Every image of a stack's chart is resolved to a digest when it is planned, through the registry's API with the stack's own sign-in, and resolved again before `apply` changes anything: a missing image or a tag that moved stops it, named. A change that needs downtime (a migration that is not rolling, a move between platforms, a platform's rollout) is shown by `diff` and taken only once a person accepts it, with `--accept-downtime` in CI; tested against a fake registry in process. Not built: installing a runtime because a stack asks for sandboxes, templates declared by a chart, and External Secrets Operator. `differently remove` [takes a stack away](stacks/deploy.md#remove-a-stack) with its managed needs, after a reviewed plan; tested against a fake cluster, fake tools and fake cloud CLIs, not run on a real account. The local console's Applications page [edits the same entries with the same code](stacks/deploy.md#from-the-local-console): it reads the chart's description, shows the contract check and each need as the planner has it, reviews with `diff`'s own output and applies; verified through the packaged console on a local kind cluster, where nginx became ready and a second review found no changes. `differently render` writes what apply would do for a stack on each platform (OpenTofu configurations, Helm's values, the steps in order, no secret value) and `differently apply --from` applies that folder after an edit, against fakes only ([render](stacks/render.md)). Where this is going, compared with other tools: [the end state](stacks/overview.md) |
| The same ingress on every cluster | 🟡 kind, and GKE once | `runtime.ingress` makes `differently cloud apply` install Traefik as IngressClass `differently`, cert-manager and a ClusterIssuer `differently` (Let's Encrypt or self-signed) on every cluster, so the same two names work on every cloud; diff reports the load balancer's address for DNS, and `differently cloud ingress --context` does the same on any cluster ([guide](guides/infrastructure-file.md#ingress-and-certificates)). Run on kind with self-signed certificates (`make ingress-check`), and on GKE on 2026-12-04, where Let's Encrypt certificates were issued for `sslip.io` names of the load balancer's address ([the run](stacks/verification.md#run-on-google-cloud-december-4-2026)). Not run on AKS or EKS. `differently apply` gives a stack those names when its chart describes its `ingress` values ([guide](stacks/deploy.md#how-the-application-is-reached)), checked together on kind by `make ingress-check`; on any other chart the person installing sets the class, issuer annotation and TLS values. The DNS records are made by the separate [reviewed DNS command](guides/dns.md): a DNS entry that names the stack points each host of its release's Ingresses at the address the controller gave it. A part with an Ingress of its own, such as OpenWork's Workbot, gets the same class, issuer and a certificate Secret of its own ([a part's own Ingress](stacks/chart-contract.md#a-parts-own-ingress)), checked with the real Helm, not on a real cluster. A stack with no domain yet may ask for a [trial address](stacks/deploy.md#a-trial-address-with-no-dns), `inputs.address: trial`: `diff` names it after the controller's address under `sslip.io`, a public DNS service run by a third party, for trials only; tested against the fake cluster, not yet on a real one. HTTP to HTTPS redirect and the DNS challenge remain open. |
| Worker and Function needs | 🟡 local runtime and API fixtures | A Kubernetes application used a Cloudflare Worker with a Durable Object and a Vercel Function. Hosted provisioning was exercised with fixtures. [Edge needs](stacks/edge-functions.md). |
| Application DNS and egress | 🟡 local traffic and provider fixtures | Reviewed DNS changes for five providers (Cloudflare, Vercel, Route 53, Cloud DNS, Azure DNS): A, AAAA, CNAME and TXT records, and at a zone's apex Cloudflare's flattened CNAME, Vercel's ALIAS or a Route 53 alias to a load balancer. A DNS entry that names a stack writes every record the stack's addresses need, read from its platform: the Ingress addresses on a cluster, ACM's validation records and the load balancer on ECS on Fargate, the load balancer's address on Cloud Run, and Azure's verification TXT record with the CNAME or A record on Container Apps. Tested against fakes of each provider's API and of each platform, and Route 53 through the real AWS CLI against a local endpoint; no record has been written to a public zone. `differently status` and the local console read each entry the same way and say whether its records still match, and the diff job of `differently setup ci github` does for an entry whose zone its identity already reads ([see whether the records still match](guides/dns.md#see-whether-the-records-still-match)); tested against a fake Route 53 and cluster, not run on GitHub. Kubernetes NetworkPolicy changes switched which local HTTP peer an application could reach. [DNS](guides/dns.md) and [egress](stacks/deploy.md#control-outbound-traffic-from-application-pods). |
| An application without Kubernetes | 🧪 fakes of each cloud's tools | A stack runs on its target's cluster, or with no cluster on ECS on Fargate, Cloud Run or Container Apps, translated from the same chart; `runsOn` overrides the choice ([guide](stacks/without-a-cluster.md), [where a stack runs](stacks/platforms.md)). Built: the platform foundation, targets without a cluster, ECS on Fargate, Cloud Run and Container Apps (on Container Apps a host whose paths go to several apps, as OpenWork's gateway does, included), turned on and tested against fakes of `aws`, `gcloud`, `az` and OpenTofu with the real Helm. A stack is judged by its own profile and parts, and what a chart asks that a container service cannot keep (`strategy: Recreate`, `subPath`, a native sidecar) or a stack's `ingress` is kept or refused by name, never ignored. A health job on each such target writes every stack's health to the target's bucket for `differently status` and the console, with declared rights, and says when a stack's signed feed has an update ready, which it does not take ([the health job](stacks/platforms.md#the-health-job)). No container service has run in a real cloud account. |
| Automatic updates of an application | 🟡 tested in process | A stack's `version` may be a range (`^0.18.0`), and `updates.auto` keeps it on the newest version a feed signed by the chart's author allows, inside a window, through the same steps as `apply`, with a health watch and a rollback when the migration can be undone ([guide](stacks/updates.md)). The updater runs as a CronJob Differently installs beside the application (`runner: cluster`) or as `differently update --due` anywhere (`runner: external`); `differently feed` signs the feed. For a stack with managed needs on AWS, Google Cloud or Azure, the CronJob's service account gets an [updater identity](stacks/updates.md#a-stack-with-managed-needs) through the cloud's workload identity, tested against fake cloud CLIs only; apply records the rights it gave, and an updater whose release needs more [stops before changing anything](stacks/updates.md#when-the-updater-needs-more-rights) until a person's apply gives them. The local console has the switch and the window. Every report (`update`, `--check`, `--due`, `status`, the console, and `-o json` for agents) says why a newer version waits and the command that moves it on, including the setup-file change when a version's `stack.yaml` changed its settings; a person can accept a version's downtime for the updater to take inside the window. A stack on a container service is updated by a person or `runner: external`, with its record beside its state in the target's bucket; Differently runs nothing in the account that updates it, and the scheduled updater with deploy rights is not built; the target's health job reads the signed feed and says when an update is ready, in `differently status` and the console. A version that needs downtime waits for a person. Tested against a fake cluster and real Helm in process. OpenWork publishes no feed yet. |
| An application deployed from GitHub Actions | 🟡 generated and linted | `differently setup ci github` writes a workflow that posts `differently diff` on each pull request and runs `differently apply` on each merge, for the stacks whose `ci` names the repository ([guide](stacks/ci.md)). Each job signs in with GitHub's OIDC token as an identity that trusts only the repository's pull requests (diff) or its branch (apply): an IAM role, a workload identity pool and service account, or a managed identity with a federated credential. The command prints that trust or creates it with `--create`, and grants no rights; the diff identity reads no secret value and writes nothing (`diff --no-state-lock`). Not built: a diff job for a target whose stacks may run on its cluster, next as an identity that trusts a GitHub environment with required reviewers. A stack uses the updater or CI, not both. Golden workflows for AWS, Google Cloud and Azure pass actionlint, and `--create` is tested against fake cloud CLIs. Not run on GitHub or in a real cloud account. |
| Removing an application | 🟡 | `differently remove STACK` takes a stack away in one reviewed step: a snapshot of each managed need whose recipe has one, the updater, the deployment, its Secrets, the needs it runs as containers, then its managed needs and the stack identity. It refuses while the state says a need has deletion protection on and never deletes an `existing:` need ([remove a stack](stacks/deploy.md#remove-a-stack)). The volumes, shares, their backups and the logs stay; a new installation taking them back is planned. Taking a stack out of the file still removes nothing. Tested against a fake cluster with the real Helm, a fake tool and fake cloud CLIs; nothing removed on a cloud. |
| OpenWork Den on an existing cluster | ✅ local Kubernetes | The official 0.18.75 chart, Web, API, MySQL migration and first-admin sign-in ran on kind. An OpenWork project key drove the real OpenSandbox provider suite. [Install and verify Den](../examples/stacks/openwork/install/local/README.md). |
| The clusters in a file | 🟡 | `differently cloud diff` and `differently cloud apply` with the clusters in `differently.yaml` version 2 (or an older `infrastructure.yaml`): one GKE, AKS or EKS cluster shape, OpenSandbox and ownership labels per target ([guide](guides/infrastructure-file.md)); tested against fake cloud CLIs, and diff read a real Azure subscription. `differently cloud render` writes the same clusters as generated files (a Terraform configuration per target, over the `terraform-aws-modules` modules on AWS, applied with the installed OpenTofu or Terraform with its state in the target's bucket); the files are validated against the pinned providers in CI (also with Terraform 1.17.3, locally). `cloud apply` renders into `~/.differently/cache/<folder>/rendered` and deploys with `tofu` or `terraform` after showing what changes, or creates directly with `--add-only` (tested against fake CLIs and a fake Terraform tool). A target may name [an existing network](guides/infrastructure-file.md#an-existing-network) (an AWS VPC, a Google Cloud subnetwork in a Shared VPC or not, an Azure virtual network), which diff checks through the cloud's CLI before anything is created; tested against fakes of those CLIs only. `cloud apply` created a GKE cluster on a real project once, on 2026-12-04 ([the run](stacks/verification.md#run-on-google-cloud-december-4-2026)), and nothing on AWS or Azure. `differently cloud destroy TARGET` undoes it in one reviewed step once no stack is deployed on the target: what the stacks shared or `remove` kept, the ingress controller, everything in the target's state, then the state bucket ([destroy a target](guides/infrastructure-file.md#destroy-a-target)); tested against a fake Terraform tool and fake cloud CLIs, nothing destroyed on a cloud. No VM layouts or KVM node pools. `differently cloud bootstrap` gives an Azure target a Deploy to Azure link that runs `cloud apply` inside the subscription as an identity limited to its resource group ([design](architecture/install-from-a-browser.md)); each release declares the runner's rights in `deploy/bootstrap/rights.json`, the template is generated from them and records them, and a release whose runner needs more stops before changing anything with a new approval link ([re-approval](architecture/install-from-a-browser.md#when-a-release-needs-more-rights)); tested against fakes, not deployed in a real subscription, and not built for AWS or Google Cloud (their approval forms are designed). An Azure target without a cluster has its own template whose runner is a Container Apps job that runs `cloud apply` and then `differently apply` for the target's stacks, as an identity that may assign only Key Vault Secrets User, in its resource group, to service principals other than itself ([design](architecture/install-from-a-browser.md#a-target-without-a-cluster)); tested against fakes, not deployed in a real subscription |
| TypeScript and Python SDKs | ✅ | Tested against mock servers (`sdk/*/test*`) |
| Go client | 🟡 | `pkg/client`, used by the CLI; not yet a polished SDK ([E15](backlog.md#e15-go-sdk-polishing)) |
| Prometheus metrics, structured logs | ✅ | `internal/metrics` |

**Exit criteria.** Met, except a recorded multi-replica run against Postgres
([E5](backlog.md#e5-postgres-in-ci-failover-and-scale)).

## Phase 1: Private microVM backend

**Goal (revised by the move to OpenSandbox).** A private runtime on infrastructure the
operator controls, under Differently's policies. Originally this was
Differently's own Firecracker node agent; it is now OpenSandbox, installed
with its own tooling and registered as a pool with `trust: private`.

| Item | Status | Where / notes |
|---|---|---|
| `opensandbox` adapter | ✅ live (Docker, Kubernetes, Fast Sandbox) | `internal/adapters/opensandbox`; fake-server tests plus `TestLiveOpenSandbox` against OpenSandbox `release-1.2.0` on each runtime, recorded and replayed in every `go test` ([spike](research/opensandbox-spike.md)) |
| OpenSandbox as the default private runtime | ✅ decided | The Helm chart's `opensandbox:` values render a pool named `opensandbox` |
| OpenSandbox Kubernetes runtime | ✅ live (single node) | Single-node k3s on Azure, 2026-10-29: e2e 14/14 (every test it then had) with a snapshot registry (stop/start, snapshots, fork), signed port URLs and egress policy, and recorded adapter runs; not repeated since; the runtime as `differently cloud opensandbox` installs it, with the chart and a sandbox, runs on kind in CI (`make opensandbox-cluster-check`), and ran on GKE (2026-12-04, and with `v0.1.0-rc.11` on 2026-12-10, when stop and start, snapshots and fork also ran there with the registry `cloud apply` creates), never on EKS or AKS; node drain not run ([POC 12](proof-of-concepts.md#poc-12-opensandbox-kubernetes-runtime)) |
| OpenSandbox Fast Sandbox (Firecracker microVMs) | ✅ live (one KVM node) | First on a single node under nested KVM, then on a two-node k3s cluster on Azure with a dedicated KVM node: the recorded adapter scenario, 14 of the end-to-end suite's then 18 tests on the microVM pool, and Workbot's desktop (streamed, paused and resumed with memory, forked, idled and woken); a pause takes minutes ([azure-vms.md](deploy/azure-vms.md), [E18](backlog.md#e18-fast-sandbox-spike)) |
| End-to-end suite against a real OpenSandbox server | ✅ | `test/e2e` runs Postgres, `differently-server` and OpenSandbox 1.2.0 on the Docker runtime (14/14, arm64 Colima) and the Kubernetes runtime (14/14, k3s on Azure, Helm install), every test it then had, and on a Fast Sandbox microVM pool (14 of its then 18 tests ran, and passed), all on 2026-10-29. CI has run it on the Docker runtime on every pull request since 2026-11-10; the other two runs have not been repeated ([results](../test/e2e/README.md)) |
| Sandbox egress control | 🟡 | Per pool: `egress: none` or `allowlist`, enforced by OpenSandbox's egress sidecar (deny-all checked with Docker and Kubernetes, allowlist checked with Kubernetes); placement filters on the configured mode, and creation verifies the OpenSandbox runtime policy. Per-request destination lists remain open ([E19](backlog.md#e19-opensandbox-network-policy-and-egress)) |
| Node agent: lifecycle, capacity, heartbeat, `doctor` | ⛔ | Removed (`internal/agent`, `cmd/differently-agent`) |
| Firecracker API client | ⛔ | Removed (`internal/firecracker`) |
| Guest agent over vsock | ⛔ | Removed (`internal/guest`, `cmd/differently-guest`); the command runner moved to `internal/localexec` for `devhost` |
| Per-VM tap, /30, iptables isolation | ⛔ | Removed; isolation and egress are the runtime's |
| Stop/start, disk snapshots, fork pinned to node | ⛔ | Each OpenSandbox runtime provides its own (stop/start on Kubernetes, pause/resume on Docker and Fast Sandbox) |
| Restart recovery ([POC 2](proof-of-concepts.md#poc-2-agent-restart-semantics-in-kubernetes)) | ⛔ | Backend outages are now [POC 13](proof-of-concepts.md#poc-13-opensandbox-outage-and-recovery) |
| Firecracker pool adapter (multi-agent placement, routing) | ⛔ | Removed (`internal/adapters/firecracker`) |
| Helm chart with agent DaemonSet | ⛔ | The chart now deploys the control plane only, with an egress rule to OpenSandbox on port 80 |
| Terraform for AWS | 🟡 | `deploy/terraform/aws`; creates EKS with a KVM node group, which only Fast Sandbox needs; not run |
| Kernel and rootfs build scripts, systemd unit | ⛔ | Removed (`deploy/images`, `deploy/systemd`) |
| Any run on real KVM ([POC 1](proof-of-concepts.md#poc-1-firecracker-on-real-kvm), [E1](backlog.md#e1-firecracker-on-real-kvm)) | ⛔ | The agent's e2e suite booted real microVMs under nested virtualization on Colima before removal; KVM through OpenSandbox is [E18](backlog.md#e18-fast-sandbox-spike) |
| Jailer ([E4](backlog.md#e4-firecracker-jailer)) | ⛔ | Differently no longer launches a VMM |
| Authenticated agent channel ([E3](backlog.md#e3-authenticated-agent-channel)) | ⛔ | No agent channel; pools hold a backend credential by reference |
| Inbound ports on Firecracker ([E6](backlog.md#e6-preview-urls-for-firecracker-pools)) | ⛔ | OpenSandbox pools expose ports when OpenSandbox serves them without request headers |

**Exit criteria (revised), met 2026-10-29.** The end-to-end suite passes
against a real OpenSandbox server with the Docker runtime; E18 (Fast
Sandbox) and POC 12 (Kubernetes runtime) recorded. The original criteria
(POC 1, 2 and 9 on `.metal`) are obsolete.

## Phase 2: Hybrid placement and external providers

**Goal.** Policy-gated use of external providers next to private pools, with
an operator-visible record of what left private infrastructure.

| Item | Status | Where / notes |
|---|---|---|
| Classifications, overflow, explicit external approval | ✅ | `internal/policy`, `internal/config` |
| Placement explanation per sandbox | ✅ | `GET /v1/sandboxes/{id}/placement` |
| Trust report | ✅ | `GET /v1/admin/trust-report`; per-pool declared isolation; limitations from `limitations` in `internal/server/admin.go` |
| Daytona adapter | ✅ live (container class) | `internal/adapters/daytona`; `TestLiveDaytona` and a Differently server against a live account, 2026-10-29; the VM class (pause, memory snapshots) not run; resources not sent, because Daytona refuses them with a snapshot |
| Freestyle adapter | ✅ live | `internal/adapters/freestyle`; `TestLiveFreestyle` and a Differently server against a live account, 2026-10-29, on the default snapshot |
| OpenSandbox as an external pool | ✅ | `trust: external` pools follow the usual approval rules; trust must be declared |
| HTTP plugin protocol and `remote` pools | 🟡 | `pkg/adapter/adapterhttp`; round-trip tests, and the [acid test](acid-test.md) levels 0–2 run through it ([E0.34](backlog.md#e0-correctness-and-security-fixes-from-the-code-review)); no third-party plugin checked; no protocol-version check yet |
| Usage and cost estimates | ✅ | `GET /v1/usage`; estimates only, no invoice reconciliation |
| **Live-account verification** | 🟡 | Daytona and Freestyle done; the other 12 provider adapters are tested against fakes of their published APIs and are outside the default build (`experimental_adapters` tag) ([POC 7](proof-of-concepts.md#poc-7-external-provider-live-account-verification), [E2](backlog.md#e2-external-adapters-on-live-accounts)) |

**Exit criteria.** POC 7 complete; Daytona and Freestyle rows in
[feature-parity.md](feature-parity.md) moved from 🧪 to ✅. The second part
is met (2026-10-29); Daytona's VM class (pause, memory snapshots) has not
run on an account that offers it.

## Phase 3: Solidification (next)

**Goal.** Make what exists trustworthy on real infrastructure, close the
security gaps, and add the features users hit first.

> **[E18 Fast Sandbox spike](backlog.md#e18-fast-sandbox-spike) ran on
> 2026-10-29** on one node under nested KVM, through the adapter and with
> Workbot's desktop; the same day 14 of the end-to-end suite's then 18
> tests ran on a two-node cluster and passed
> ([azure-vms.md](deploy/azure-vms.md)). Still open in the epic: isolation
> probes inside a microVM (E18.4) and steps 5 to 9 of
> [POC 11](proof-of-concepts.md#poc-11-fast-sandbox-through-the-adapter).
> Next: those, node drains and more than one KVM node.
>
> Also landed in this phase: paused sandboxes on checkpointing pools give
> their slot back, with a resume queue, preemption and lifecycle limits
> ([capacity](scheduling/capacity.md)); tenant keys see only the pools their
> policies allow in `GET /v1/capabilities`; and a separate
> [admin console](../console/README.md).

Ordered by priority. P0 items gate any production recommendation.

| Priority | Epic | Status |
|---|---|---|
| P0 | **[E18 Fast Sandbox spike](backlog.md#e18-fast-sandbox-spike)** (POC 11) | 🟡 partial: ran on one KVM node on 2026-10-29, with 14 of the end-to-end suite's then 18 tests; isolation probes (E18.4) and POC 11's steps 5 to 9 not done |
| P0 | [E0 Correctness and security fixes from the code review](backlog.md#e0-correctness-and-security-fixes-from-the-code-review) | 📋 |
| P0 | [E2 External adapters on live accounts](backlog.md#e2-external-adapters-on-live-accounts) (POC 7) | 🟡 Daytona and Freestyle live |
| P1 | [E19 OpenSandbox network policy and egress](backlog.md#e19-opensandbox-network-policy-and-egress) (replaces E12) | 📋 |
| P1 | [E21 OpenSandbox version pinning and upgrade testing](backlog.md#e21-opensandbox-version-pinning-and-upgrade-testing) (POC 13) | 📋 |
| P1 | [E5 Postgres in CI, failover and scale](backlog.md#e5-postgres-in-ci-failover-and-scale) (POC 6, 10) | 📋 |
| P1 | [E7 SSH gateway and PTY](backlog.md#e7-ssh-gateway-and-pty) | 📋 |
| P1 | [E10 Webhooks](backlog.md#e10-webhooks) | 📋 |
| P1 | [E11 OpenTelemetry tracing](backlog.md#e11-opentelemetry-tracing) | 📋 |
| P1 | [E13 Sandbox secrets by reference](backlog.md#e13-sandbox-secrets-by-reference) | 📋 |
| P1 | [E15 Go SDK polishing](backlog.md#e15-go-sdk-polishing) | 📋 |
| P2 | [E20 Credential Vault evaluation](backlog.md#e20-credential-vault-evaluation) (informs E13) | 📋 |
| P2 | [E23 Provider credential follow-ups](backlog.md#e23-provider-credential-follow-ups): external vault behind `secret:`, per-organization credentials, secrets key rotation | 📋 |
| P2 | [E8 Kueue batch lane](backlog.md#e8-kueue-batch-lane) | 📋 |
| P2 | [E16 Boat-compatible facade evaluation](backlog.md#e16-boat-compatible-facade-evaluation) | 📋 |
| P2 | [E14 Process sessions](backlog.md#e14-process-sessions) | 📋 |
| P2 | [E17 Retention and garbage collection](backlog.md#e17-retention-and-garbage-collection) | 📋 |
| — | [E1 Firecracker on real KVM](backlog.md#e1-firecracker-on-real-kvm) | ⛔ replaced by E18 |
| — | [E3 Authenticated agent channel](backlog.md#e3-authenticated-agent-channel) | ⛔ no agent channel |
| — | [E4 Firecracker jailer](backlog.md#e4-firecracker-jailer) | ⛔ no VMM in Differently |
| — | [E6 Preview URLs for Firecracker pools](backlog.md#e6-preview-urls-for-firecracker-pools) | ⛔ no Firecracker pools |
| — | [E9 Memory snapshots on Firecracker](backlog.md#e9-memory-snapshots-on-firecracker) | ⛔ runtime-dependent; see E18.3 |
| — | [E12 Per-sandbox egress allow-lists](backlog.md#e12-per-sandbox-egress-allow-lists) | ⛔ superseded by E19 |

**Exit criteria.** All P0 epics done; POC 6, 7 and 10–13 run with results
published; release gates in
[reliability-and-performance.md §7](reliability-and-performance.md#7-release-gates-proposal)
automated; first release candidate tagged from `pre-release`.

## Phase 4: Scale and ecosystem

**Goal.** Grow capacity, backends and integrations once the core is proven.
All planned; order to be set after Phase 3 measurements.

| Item | Notes |
|---|---|
| GPU sandboxes | Through a backend that offers them; Firecracker (and so Fast Sandbox) has no VFIO passthrough |
| InfrastructureAdapter: scale private pools from queue pressure | Design sketch in [adapters/specification.md §8](adapters/specification.md#8-infrastructureadapter-design-not-implemented) |
| Warm pools and pause-to-disk density | Depends on the runtime (Fast Sandbox templates and snapshots, E18) |
| Image policy: allowed registries, signature verification | Enforced by the runtime today, if at all |
| Shared or replicated snapshot storage | Restores across OpenSandbox servers |
| Sharded or `SKIP LOCKED` scheduling | Only if POC 10 shows one leader is the limit |
| OIDC/SSO for humans; key lineage | Builds on E0 key-lifetime tasks |
| More adapters (flintlock, E2B runtime, Modal, Kubernetes RuntimeClass) | Through the HTTP protocol where possible |
| Multi-region and federation | Several installations with a shared policy view |
