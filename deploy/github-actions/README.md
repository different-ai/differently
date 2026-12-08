# Deploy Differently from GitHub Actions

This folder holds two workflows:

- [differently.yml](differently.yml) installs Differently itself on a
  cluster with Helm. The rest of this page describes it.
- The stacks workflow deploys applications (stacks) from the setup file: a
  diff on each pull request and an apply on each merge.
  `differently setup ci github` writes it, with the trust it signs in with
  ([guide](../../docs/stacks/ci.md)).

Both sign in with [sign-in/action.yml](sign-in/action.yml), which turns
GitHub's OIDC token into a cloud credential on AWS, Azure or Google Cloud.
They download the CLI with [fetch-release.sh](fetch-release.sh), which checks
its SHA-256.

Use the values file produced by your local setup unchanged. Both providers run
the same Helm commands and Differently sandbox CLI. The provider choice
selects Kubernetes access for the cluster **hosting the control plane**.
Sandbox placement comes from the reviewed values and smoke pool selectors.
For the GCP k3s demo serving pools in GCP and Azure, choose
`private-kubernetes` and set `DIFFERENTLY_SMOKE_POOLS` to `gcp azure`.

## Configure a repository

1. Copy [differently.yml](differently.yml) to `.github/workflows/differently.yml`
   and copy `deploy.py`, `fetch-release.sh` and `sign-in/action.yml` into
   `deploy/github-actions/`.
   Commit your reviewed values at `infra/differently/values.yaml`, or change
   `VALUES` in the workflow. Set `VALUES_OVERRIDES` to one reviewed override
   file per line, in the same order as your local Helm invocation.
   [values.example.yaml](values.example.yaml) shows
   one SQLite control plane with an existing PVC and a private OpenSandbox
   API. Set the release and namespace in the workflow. It pins the public
   release chart and the Linux x64 CLI by SHA-256. Update each version with
   its matching digest. For a chart built by your setup flow, set
   `CHART_PATH` to its reviewed archive in the checkout and pin that
   archive's version and digest in `CHART_VERSION` and `CHART_SHA`.
   If you use a different values path, update the pull request path filter.
2. Arrange the runtime, dedicated namespace, PVC if required, network paths
   and referenced Kubernetes Secrets first. Apply the same prerequisites as
   you would with Helm locally. Keep only Secret names and keys in the
   reviewed values, including bootstrap, database and provider credentials.
   Helm stores values in its release history.
3. Create a GitHub Environment for each target you use, named
   `differently-azure`, `differently-gcp`, or `differently-private-kubernetes`.
   Set allowed deployment branches
   and reviewers there. Pull requests that change deployment files run the
   offline plan. Deployments use manual dispatch. Adjust those triggers
   and rollout settings to match your repository's process. Restrict access to the private runner group to
   repositories that own the corresponding deployment.
4. Configure the cloud trust and cluster access below. Dispatch the workflow
   with rollout off to run the credential-free offline plan on demand. After review,
   dispatch the reviewed ref with rollout on. The deploy job repeats
   validation, runs a server-side dry run, installs or upgrades the release,
   and waits for readiness. A separate smoke step checks the configured pools.
   **Roll back** is an opt-in Helm action on rollout failure. A later smoke
   failure reports a failed run and leaves the deployed revision available
   for investigation.

For a first installation, bootstrap the smoke project and credential once
using an operator account. If the installation is needed before that account
can create a project, run the deploy command in the next section first. In the
GitHub Environment, set `DIFFERENTLY_URL` to the internal HTTPS API,
`DIFFERENTLY_PROJECT` to the smoke project ID, and
`DIFFERENTLY_SMOKE_POOLS` to the space-separated pool names. Set
`DIFFERENTLY_SMOKE_KEY` as an Environment secret. Create the key against that
control plane using `differently key create ci --key-project PROJECT_ID
--ttl-hours HOURS`. The default scopes are `sandboxes:read`,
`sandboxes:write`, and `sandboxes:exec`. Verify runs a sandbox per pool and
waits for `terminated`. Submitted sandboxes also have a ten-minute TTL in
case the runner goes away during the check.

## Cloud identity and reachability

| Target | Environment variables | Cluster credential access |
| --- | --- | --- |
| AKS | `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_SUBSCRIPTION_ID`, `AKS_RESOURCE_GROUP`, `AKS_CLUSTER` | Configure an Entra federated credential for `repo:OWNER/REPO:environment:differently-azure` and audience `api://AzureADTokenExchange`. Assign Azure Kubernetes Service Cluster User Role on the target cluster. The workflow obtains user kubeconfig and uses `kubelogin`. |
| GKE | `GCP_IDENTITY_PROVIDER` (full Workload Identity Federation provider resource), `GCP_DEPLOY_SERVICE_ACCOUNT`, `GKE_CLUSTER_RESOURCE` (`projects/PROJECT/locations/LOCATION/clusters/CLUSTER`) | Restrict the provider to the owner/repository and `repo:OWNER/REPO:environment:differently-gcp`. Grant the matched principal `roles/iam.workloadIdentityUser` on the deploy service account and grant that account `roles/container.clusterViewer` where it needs cluster discovery. |

Bind the cloud identity in the deployment namespace using Kubernetes RBAC
(or the equivalent AKS Azure RBAC assignment). Grant Helm read/list/watch and
create/update/patch/delete for the kinds enabled in the reviewed chart, plus
get/list/create/update/delete for Helm’s release Secrets. The usual resources
are Deployments, Services, ConfigMaps, Secrets and ServiceAccounts. Include
read/watch access to Pods and ReplicaSets for rollout observation. Add access
for optional kinds such as Jobs, StatefulSets, PVCs, PodDisruptionBudgets,
Ingresses, NetworkPolicies or ServiceMonitors when used. Have a platform
operator install any cluster-scoped dependencies and CRDs independently.
Use a namespace dedicated to this release because Helm’s Secret storage
needs broad namespace-level reads. The workflow needs GitHub
`contents: read` and requests `id-token: write` only in the deployment job.

Use an ephemeral Linux x64 self-hosted runner labelled
`differently-deploy-azure` inside the AKS VNet (or routed network with its
private DNS) or `differently-deploy-gcp` with routes to the GKE internal
control-plane endpoint. The runner also needs routes and DNS for the internal
Differently API, plus outbound HTTPS to GitHub, the cloud identity endpoints,
and release downloads. Install Python 3, Bash, curl, shasum, tar and kubectl.
For AKS install Azure CLI and kubelogin. For GKE install Google Cloud CLI and
gke-gcloud-auth-plugin for refreshable auth. Change the GKE credential action's
endpoint setting if your environment uses a DNS endpoint or Connect Gateway.

For k3s or another private cluster, register a
`differently-deploy-private-kubernetes` runner inside its private network.
Supply a namespace-scoped, preferably short-lived Kubernetes credential in
the runner's `KUBECONFIG` before the job and name its context
`differently-deploy` or change `CONTEXT` in the workflow. The runner must be
able to reach the configured Differently API URL as well. Keep the kubeconfig
out of the repository, and use the runner's lifecycle to clean it up.

- [Azure Login OIDC](https://github.com/Azure/login#login-with-openid-connect-oidc-recommended)
- [AKS kubelogin](https://github.com/MicrosoftDocs/azure-aks-docs/blob/main/articles/aks/kubelogin-authentication.md)
- [Google Workload Identity Federation](https://github.com/google-github-actions/auth#indirect-wif)
- [GKE credentials and endpoint options](https://github.com/google-github-actions/get-gke-credentials#inputs)

## Apply the setup file

Commit pools, templates, organizations, projects and quotas as
`infra/differently/differently.yaml` ([setup file](../../docs/guides/setup-file.md)),
or change `SETUP_FILE` in the workflow. When the file exists:

- Pull requests read it with `differently diff --offline`, without a
  server. A CLI release without that flag skips this check and says so.
- A rollout applies it after Helm reports the release ready and before the
  smoke test, then runs `differently diff` again and fails unless the server
  matches. The step shows apply's plan and the server's reason for a
  refusal; the file holds credential references, never values.

`differently apply` needs an operator key. Create one for the Environment
with a lifetime, for example
`differently key create ci-setup --scope admin --ttl-hours 720`, and save it
as the `DIFFERENTLY_OPERATOR_KEY` Environment secret. Rotate it before it
expires.

Keep each setting in one file. The Helm values own the control plane and
the `opensandbox` and `providers.*` pools; the setup file owns the other
pools, templates and tenants. A pool or template in both must be the same
in both, or apply refuses it. The global policy in Helm's `config.policy`
is only the starting policy: once the setup file sets one, the server uses
that and no longer reads Helm's.
[Which file owns what](../../docs/guides/setup-file.md#which-file-owns-what)

## Run the same steps locally

```bash
python3 deploy/github-actions/deploy.py plan \
  --context my-cluster --namespace differently --release differently \
  --chart ./differently-0.1.0-rc.1.tgz --chart-version 0.1.0-rc.1 \
  --chart-sha256 41aeb065067a86a03e42a2c72dc60567bae6ebe9a679d386d118c7787e92b971 \
  --values infra/differently/values.yaml
```

Repeat `--values` for each override, in Helm precedence order.
Substitute `deploy` for `plan` with an authenticated, explicitly named
Kubernetes context. Run `python3 deploy/github-actions/deploy.py verify
--pool opensandbox` with the three Differently environment variables set.
For a multi-pool deployment pass each expected pool with its own `--pool`.
Run `python3 deploy/github-actions/deploy.py setup --file
infra/differently/differently.yaml` with `DIFFERENTLY_URL` and an operator
key in `DIFFERENTLY_API_KEY` to apply the setup file, or add `--offline` to
only read it.
The helper writes JSON with the target, ordered input digests, release revision, or
sandbox outcomes. A failed stage exits nonzero. It suppresses Helm manifests,
Helm and API diagnostics, and raw sandbox output. For detailed diagnostics
run the corresponding Helm or CLI command in a private operator terminal.
A repeat of the same inputs can advance the Helm revision while the workload
spec stays the same.

## CLI audit

`differently login` prompts when the key is missing and writes local state.
The workflow calls the CLI with explicit URL, key and project in the
environment. `differently run` creates and cleans up in one command, but
cleanup failure is diagnostic output and the convenience command does not
take a pool selector. The verifier uses existing `sandbox create --pool`,
`wait`, `exec`, `delete` and `get` to make placement and termination
explicit. `differently diff/apply` manage Differently API resources via its
setup file and do not apply Helm values; the workflow runs them after
Helm. The helper invokes Helm directly for
the same install and upgrade path an operator uses locally. The offline plan
renders install and upgrade templates. The server dry run checks live Helm
access before applying.

The automated acceptance workflow uses a disposable kind cluster and a
local OpenSandbox Docker runtime. To demonstrate the live cross-cloud
environment, the integration owner needs an approved private Kubernetes
deployment Environment, a runner with namespace-scoped access to the GCP
k3s control plane, and a project smoke credential. Use the
demo's packaged chart, `control.yaml` and the generated
`bridge-values.yaml` override, and pre-stage the same server
image, PVC, Secrets, runtimes and network bridge as the local demo install.
The demo's chart was packaged as `0.1.0-demo.c872150` from Differently
commit `c872150`. Its control plane runs in GCP's `us-central1` and its
Azure runtime is in `eastus`.
Dispatch with `DIFFERENTLY_SMOKE_POOLS=gcp azure`, then dispatch the same ref
and inputs again. Pair the run summaries with the two pool results.
