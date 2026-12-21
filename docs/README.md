# Differently documentation

New here? Read [Differently explained](explainer.md) for what it is in plain
words, then run it with the [quickstart](guides/quickstart.md), which is
three commands and needs no account or cluster. Working through a coding
agent? Point it at [Use Differently with a coding agent](guides/agents.md).

## Use it

| Guide | For |
|---|---|
| [Differently explained](explainer.md) | What it is, the five words to know, what you need to start and what can wait |
| [Vocabulary](vocabulary.md) | One word for each thing: what every term means, the familiar word it matches, and the words Differently does not use |
| [Pick what you need](guides/pick-what-you-need.md) | The smallest setup for your need, and what to add when a new one appears |
| [Quickstart](guides/quickstart.md) | Install, a local server, the first sandbox, SDK snippets, the step up to a real backend |
| [One baseline on every provider](guides/baselines.md) | One template name for each provider's own image or snapshot, what stays on its pool (sandboxes and snapshots) and how to see what each provider has and can do |
| [Questions people ask](faq.md) | Short answers on snapshots, switching providers, outages, trust and readiness |
| [Use Differently with a coding agent](guides/agents.md) | A prompt to paste, and step-by-step instructions written for the agent, also served as `/agents.txt` |
| [Organization onboarding](guides/organization-onboarding.md) | One installation per organization or a shared one, and organizations, projects, quotas, scoped keys and policies |
| [Hybrid overflow](guides/hybrid-overflow.md) | Authorizing Daytona or Freestyle as policy-gated external capacity |
| [OpenWork on Differently](guides/openwork.md) | OpenWork's sandbox contract mapped onto Differently, and Workbot computers routed across OpenSandbox, Daytona and Freestyle |
| [Keys and providers](guides/keys-and-providers.md) | Storing provider keys in Differently, switching providers for new sandboxes, rotating provider and API keys, the bootstrap token, backing up the secrets key |
| [Keep an installation in version control](guides/installation.md) | One `differently.yaml` as the source of an installation: `differently init`, `open` and `installation`, how commands find the file, and where generated output goes |
| [Keep the setup in a file](guides/setup-file.md) | `differently diff` and `differently apply`: pools, policies, templates, organizations, projects and quotas in a file in your repository |
| [Keep the clusters in a file](guides/infrastructure-file.md) | `differently cloud diff` and `differently cloud apply`: one cluster shape for Google Cloud, Azure and AWS targets in `differently.yaml`, deployed as each cloud's native files through the signed-in cloud CLIs |
| [Choose where sandboxes run](guides/sandbox-choices.md) | Which features each runtime and provider gives, what turns the rest on, and where each cloud stops. |
| [OpenSandbox pools](guides/opensandbox-pools.md) | The default private runtime, and how to register an OpenSandbox server that you or someone else runs |
| [The local console](guides/local-console.md) | How `differently console` opens its own window, the session link, and the address of every screen |
| [Admin console](../console/README.md) | The separate admin app, as static files on any host or on Node with Better Auth sign-in, with CORS and how to reach a private Differently |
| [Provider catalog](providers/README.md) | Every backend Differently can place sandboxes on, with its tested status, capabilities and configuration, and how to add one |
| [API reference](../api/openapi.yaml) | The OpenAPI 3.1 contract, also served at `/openapi.yaml` |
| SDKs | [TypeScript](../sdk/typescript/README.md), [Python](../sdk/python/README.md), [Go](../pkg/client/client.go) |

## Deploy and operate it

| Guide | For |
|---|---|
| [Deployment overview and support matrix](deploy/README.md) | Where to run it, and what is tested, documented or unverified |
| [One server and a provider account](deploy/one-server.md) | The smallest setup that isolates sandboxes: one process and a Freestyle or Daytona account, with no database |
| [One Docker host](deploy/docker.md) | The real stack from published images, with one downloaded Compose file and a first sandbox in a container |
| [One Linux VM on any cloud](deploy/single-vm.md) | The quickest team setup, with k3s, OpenSandbox and Differently on Azure, AWS, Google Cloud or bare metal |
| [Azure VMs serving OpenWork](deploy/azure-vms.md) | A verified two-VM install with Fast Sandbox microVMs, managed Postgres, a registry and Key Vault, and Freestyle and Daytona as external pools |
| [Google Cloud VMs](deploy/gcp-vms.md) | The same two-VM layout on Compute Engine with Cloud SQL, Artifact Registry and Secret Manager (documented, not run) |
| [Prerequisites](deploy/prerequisites.md) | For a Kubernetes installation: a cluster, a volume and an OpenSandbox server (or another backend). Postgres only for several replicas |
| [Kubernetes (existing cluster)](deploy/kubernetes.md) | Helm install to first sandbox |
| [AWS](deploy/aws.md), [Google Cloud](deploy/gcp.md), [Azure](deploy/azure.md) and [bare metal](deploy/bare-metal.md) | Environment-specific notes |
| [Air-gapped](deploy/air-gapped.md) | Mirroring artifacts, no-egress operation |
| [Day-2 operations](deploy/day-2.md) | Upgrades, migrations, backups, drains, uninstall |
| [Hardening checklist](security/hardening-checklist.md) | Before production |

## Understand it

| Document | Contents |
|---|---|
| [Feature parity](feature-parity.md) | Differently compared with Boat, Daytona, Freestyle, E2B and OpenSandbox, and the backend capability matrix |
| [Competitive landscape](competitive-landscape.md) | Ownership models and where Differently fits |
| [OpenSandbox spike](research/opensandbox-spike.md) | What OpenSandbox offers as a backend or foundation, observed and read |
| [Fast Sandbox pause time](research/fast-sandbox-pause-time.md) | Where a desktop's pause spends its time, what cut it, and the upstream patches for the rest |
| [Cloud integrations against the standards](research/cloud-integration-standards.md) | Where the Google Cloud, Azure and AWS integrations follow a standard, where they use something of our own, and ten changes ranked |
| [Need recipes and self-serve defaults](research/need-recipes.md) | A design: one reviewed way to run MySQL, PostgreSQL and Redis per cloud and profile, and defaults a person can accept, adjust or replace |
| [AWS readiness](research/cloud-readiness-aws.md) | What would make the first real run of an application on AWS fail, found before spending anything, and the checklist for that run |
| [Azure readiness](research/cloud-readiness-azure.md) | What would make a first real run on Azure fail (cluster, MySQL, Redis, state, sign-in), how each was checked, and the checklist before it |
| [Google Cloud readiness](research/cloud-readiness-gcp.md) | What would make the first real deployment to Google Cloud fail, and the checks to do before it |
| [Architecture RFC](architecture/README.md) | Layers, components, request lifecycle, state machine, HA |
| [Security and trust model](security/trust-model.md) | Threats, boundaries, enforced controls, residual risks |
| [Adapter specification](adapters/specification.md) | The backend contract and the HTTP plugin protocol |
| [Applications from their own chart](stacks/overview.md) | The desired end state for deploying applications and the case for it: what the author ships, what the customer writes, what `apply` does in order, needs, comparisons with Helm, Terraform, Pulumi, Alchemy, Score, KubeVela, Radius and Crossplane, and a dated table of what is built |
| [The chart contract](stacks/chart-contract.md) | The six things a Helm chart must do before Differently can deploy the application in it, and `differently chart check`, which reports what a chart is missing |
| [Verifying stacks on real accounts](stacks/verification.md) | The runbook for the first real run: each step's commands, what success looks like, its cost, how to remove it, and what has never been run |
| [Deploy applications with a coding agent](guides/agents-applications.md) | Step-by-step instructions for an agent whose person asked to deploy a whole application, also served as `/agents-applications.txt` |
| [Deploy an application from its chart](stacks/deploy.md) | `stacks` in the setup file: what `differently apply` does with a chart in order, how a database is given to it, updates and a failed migration, and what is not built |
| [Deploy an application with no cluster](stacks/without-a-cluster.md) | The short path for someone with a chart and a cloud account: the file, the two commands and what each prints on ECS on Fargate, Cloud Run and Container Apps, the DNS records to make, and where it stops |
| [Where a stack runs](stacks/platforms.md) | A stack on its target's Kubernetes cluster or, with no cluster, on ECS on Fargate, Cloud Run or Container Apps: how the platform is chosen, what a chart may contain, how each object becomes the platform's own resource, and what is built |
| [Render a stack](stacks/render.md) | `differently render`, which writes what `apply` would do for a stack as OpenTofu configurations, Helm's values and ordered steps, with no secret value; `differently apply --from`, which applies that folder after an edit; and taking the folder over, with no support promise |
| [Automatic updates](stacks/updates.md) | A version range, the chart author's signed update feed and an update window: `differently update`, the updater in the cluster or on a schedule of your own, what makes an update wait for a person, and what is trusted |
| [Deploy stacks from GitHub Actions](stacks/ci.md) | `differently setup ci github`: a workflow that posts `differently diff` on each pull request and runs `differently apply` on each merge, signing in with GitHub's OIDC token and no stored cloud key; the `ci` field, the two identities it signs in as, and choosing between CI and the updater |
| [Store drivers](adapters/stores.md) | Where Differently keeps its own records, the drivers in a build and the contract for adding one |
| [Maintaining and improving Differently](maintaining.md) | For agents and maintainers: where to change what, the verification ladder, recorded runtimes, performance, traps |
| [Placement policy](scheduling/placement-policy.md) | Merge rules, strategies, overflow, quotas, fairness |
| [Capacity](scheduling/capacity.md) | Pool slots, paused sandboxes that give theirs back, the resume queue, preemption and lifecycle limits, with a model of real usage |
| [Storage and lifecycle](storage-and-lifecycle.md) | Persistence, snapshots, fork, portability limits |
| [Reliability and performance](reliability-and-performance.md) | SLOs, benchmarks to run, chaos tests |
| [Sandbox acid test](acid-test.md) | One incremental test for every sandbox provider, to publish real numbers and file issues upstream. Levels 0 to 2 run today |
| [Acceptance scenarios](acceptance-scenarios.md) | Scenarios A to L and the tests that cover them |
| [End-to-end suite](../test/e2e/README.md) | The real stack against an OpenSandbox server, and where it was verified |

## Plan it

| Document | Contents |
|---|---|
| [Roadmap](roadmap.md) | Phases 0 to 4 with current status |
| [Backlog](backlog.md) | Epics and tasks with acceptance criteria |
| [Proofs of concept](proof-of-concepts.md) | Risks and the experiments that retire them |
