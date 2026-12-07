# Install Differently from the local wizard

Run `differently setup install`. The CLI opens a loopback-only browser session. Use the same session to deploy or download a pinned Helm configuration. The browser and the unattended CLI call the same plan and deployment code.

1. Choose where applications reach the API. Azure and Google Cloud can host the API and sandboxes together. Choose **Cloudflare** to deploy the public API as a Worker, then add an Azure or Google Cloud sandbox environment. The wizard shows cloud CLI identities, offers browser sign-in or sign-in again, and lists the destinations visible to those CLIs. Pick a deployment destination and a running GKE or AKS cluster with a matching kubeconfig context. Review shows the CLI account, destination ID, region and Kubernetes context. The selected CLI identity is used for cloud discovery. Helm uses the credentials in the matching kubeconfig context. Export remains available when you supply the destination, region and context for another machine. Deploying needs `helm` on this machine: when it is missing the step shows the official install command with a **Run this for me** button, and a command that asks for your password is shown for you to run in a terminal ([tools](../deploy/prerequisites.md#tools-beside-the-cli)).
2. The **Primary pool** defaults to the VM-backed Kubernetes workers in the Azure or Google Cloud environment you selected. This default uses an existing OpenSandbox runtime and asks you to confirm shared-kernel containers. For an isolated microVM, choose **Fast Sandbox microVMs** under **Additional settings** and enter a prepared template ID. Deploy checks that the selected workers advertise KVM. Daytona and Freestyle can also be the only pool on a new control plane. With a private primary, open **Add execution pool** to choose one optional hosted overflow pool. Overflow is off by default. Differently uses the hosted pool when no eligible private pool is ready and policy permits the placement. The review lists the primary and overflow pools.
   If a cloud is not ready yet, the wizard says why and offers the step that fixes it, under the cloud's status. See [Get a cloud ready from the wizard](#get-a-cloud-ready-from-the-wizard).
3. Review the deployment. The default uses one control-plane pod, SQLite on one 10 GiB persistent claim, a maximum of three active sandboxes and a 900-second default TTL. It installs into the named namespace of an existing cluster. The plan lists expected resources, required Secrets and the commands it will use. Put node labels, a StorageClass, network ranges, an existing service account, TLS ingress and image overrides under **Additional settings**.

To add pools later, open **Manage and add pools**. For a second private Azure or Google Cloud OpenSandbox pool, export and apply additional pool configuration using the [project client setup](project-client.md#operator-setup). To connect Daytona or Freestyle later, open the install wizard from the local console and select **Existing control plane**. **Connect only** registers and verifies the provider with placement disabled. Choose **Allow overflow** or **Use this provider for new work** to change placement. Existing project and organization restrictions still apply.

The cloud path deploys to a running AKS or GKE cluster, which the wizard can create for you, and the private-pool path requires an OpenSandbox runtime in that cluster. The wizard checks each listed cluster for the `opensandbox-server` Service in `opensandbox-system` and, when it is missing, offers **Install OpenSandbox** (below). Deploy stores the installed server's API key in the plan's runtime Secret, so you do not copy it by hand. You can also install OpenSandbox yourself following [the Kubernetes guide](../deploy/kubernetes.md#2-install-opensandbox-and-choose-its-runtime), or choose Daytona or Freestyle as the primary pool. Deploy creates or reuses the claim and Secrets, then runs Helm upgrade or install and checks rollout readiness. If a run is interrupted, retry the same plan. Already-created credential Secrets are reused. Open management to inspect the readiness and pool limits through a private Kubernetes API forward. **Test sandbox** runs an exec command and waits for sandbox termination. AWS and on-premises remain coming soon.

### Cloudflare API domain

Choose a Cloudflare account and a public hostname in a zone you control, such as `api.example.com`. Provide a separate public HTTPS origin, such as `https://origin.example.com`, that reaches the Differently server in the selected Azure or Google Cloud cluster. Use Kubernetes ingress with a DNS record and TLS Secret, or configure an existing HTTPS tunnel to that service. Wrangler must be on PATH and authorized for the selected account and zone. The wizard installs the Helm control plane, compares the HTTPS origin's installation ID with the Kubernetes service, deploys the Worker and checks the public domain. Cloudflare VM sandbox execution remains unavailable.

With the Cloudflare CLI (`cf`) available and signed in with Zone Read access, the wizard lists active zones for the selected account. Select a zone and enter a subdomain to compose the public hostname. The full hostname appears in the reviewed plan and the Worker export. **Enter a hostname manually** also works when discovery is unavailable. Wrangler checks publishing permissions during deploy.

Give applications the public API URL and their own project-scoped keys. The Worker forwards the keys to the configured HTTPS origin and streams the API responses. The Kubernetes control plane owns placement, credentials and durable state. By default it runs as one pod and stores its records in SQLite on the selected cluster’s persistent volume. The Worker uses no Cloudflare database or storage binding. The Worker serves the API, version and schema. The [separate sandbox browser gateway](../../deploy/gateway/README.md) serves browser links for applications inside a sandbox.

A Cloudflare-native control plane would be a separate deployment mode. SQLite-backed Durable Objects are the better starting point for that mode because they provide transactional, strongly consistent per-installation storage and alarms for background reconciliation. D1 provides SQL through a Workers binding. Either option would require moving the Go control-plane behavior into a Workers-compatible runtime and proving admission, job retries, quotas, and workspace writer handoffs there. Sandbox execution would still use a separately configured provider. [Cloudflare storage options](https://developers.cloudflare.com/workers/platform/storage-options/)

## Get a cloud ready from the wizard

When the cloud CLI cannot list clusters, or lists none that kubectl can reach, the wizard shows the cloud's own reason instead of a generic error, and offers the step it can take for you. Each step shows the commands it runs, and runs only after you select it.

| What the wizard found | Step it offers | What runs |
| --- | --- | --- |
| The Kubernetes Engine API is off in the Google Cloud project | **Turn on Kubernetes Engine API** | `gcloud services enable container.googleapis.com` |
| The Azure subscription is not registered for AKS | **Register AKS for this subscription** | `az provider register --namespace Microsoft.ContainerService --wait` |
| `gke-gcloud-auth-plugin` is not on PATH | **Install the GKE auth plugin** | `gcloud components install gke-gcloud-auth-plugin`. If your gcloud came from a package manager, install the plugin with it instead |
| A running cluster has no kubeconfig context | **Connect kubectl to CLUSTER** | `gcloud container clusters get-credentials` or `az aks get-credentials` |
| No running cluster, or the API was off | **Create a Kubernetes cluster** | Turns on the API (or registers AKS), creates the cluster, then connects kubectl to it |
| The setup file has an Azure target whose cluster is not found, with or without `az` | **Create CLUSTER from the Azure portal** | Nothing here: the step shows the Deploy to Azure link, the setup to paste and the steps (sign in to the named subscription, review, approve). Azure runs `differently cloud apply` for the target ([install from a browser](infrastructure-file.md#install-a-target-from-a-browser)) |
| A cluster has no OpenSandbox server | **Install OpenSandbox on CLUSTER** | Helm installs OpenSandbox's `base`, `controller` and `server` charts, after storing a generated API key in a Secret |

**Create a Kubernetes cluster** asks for a name and a location (and, on Azure, a resource group, which it creates if needed). On Google Cloud it creates a GKE Standard cluster with two `e2-standard-4` nodes, Dataplane V2 so NetworkPolicy is enforced, and Workload Identity. On Azure it creates an AKS cluster with two `Standard_D4s_v5` nodes and Cilium, without an SSH key. The cloud bills the nodes (and, on GKE, the cluster fee) until you delete the cluster. Creation takes 5–15 minutes. The wizard shows each step while it runs and refreshes when it finishes, so the new cluster appears as a Kubernetes target.

**Install OpenSandbox** installs OpenSandbox 1.2.0 from charts built into the CLI ([vendored](../../deploy/opensandbox/README.md) from OpenSandbox's source at the commit the cross-cloud demo ran, because OpenSandbox publishes no Helm repository). It creates namespace `opensandbox` for sandboxes. It installs the CRDs (chart `base`, which creates `opensandbox-system`), then stores a generated API key in Secret `opensandbox-api-key` there, reusing one that exists. Then it installs the controller and the API server with Docker Hub images pinned by digest. Sandboxes use OpenSandbox's Kubernetes runtime: containers that share the node's kernel. It uses the cluster's existing nodes, keeps the server behind a ClusterIP Service and enables no snapshot registry, so pause and snapshots stay off (the plan offers exec and files). The key never appears in a command line or in the step's output.

Billing that is not enabled, missing permissions and an expired sign-in are explained, not fixed: they need the cloud console or another person.

The server runs a step only when discovery offers it again for the same signed-in account at the moment you select it, and it builds every command itself from validated names. The browser cannot send a command.

The same steps work from a terminal. Without a step name, `prepare` prints what discovery found, with the offered steps, as JSON. With one, it prints the commands and runs them only with `--yes`:

```bash
differently setup install prepare --cloud gcp --account PROJECT_ID
differently setup install prepare enable-api --cloud gcp --account PROJECT_ID --yes
differently setup install prepare create-cluster --cloud gcp --account PROJECT_ID --cluster differently --location us-central1-a --yes
differently setup install prepare create-cluster --cloud azure --account SUBSCRIPTION_ID --cluster differently --location eastus --resource-group differently --yes
differently setup install prepare install-opensandbox --cloud gcp --account PROJECT_ID --cluster differently --location us-central1-a --yes
```

To keep the clusters in your repository instead of creating them one at a
time, describe them in `differently.yaml` and run `differently cloud
apply`. It deploys each target with the OpenTofu or Terraform you have
installed, then installs OpenSandbox; `--add-only` runs the same create and Install
OpenSandbox commands as the wizard instead. [Keep the clusters in a file](infrastructure-file.md)

## Use a reviewed plan from a terminal

Export includes the chart archive, version and SHA-256, the Helm values, the reviewed request, prerequisites and the command arguments. Put API keys in Kubernetes Secrets or pass an existing key from a protected local file. The archive contains Secret references.

```bash
differently setup install plan install-request.json
differently setup install export install-request.json --archive differently-install.zip
differently setup install deploy install-request.json --plan-id REVIEWED_PLAN_ID
```

Use `--provider-key-file` to supply a Daytona or Freestyle API key if the referenced credential does not yet exist. Cloud authentication continues to use the local `gcloud` and `az` sessions. [Kubernetes prerequisites and deployment](../deploy/kubernetes.md) · [Keys and providers](keys-and-providers.md)

## Verification

The Azure and Google Cloud keyboard workflows required three explicit choices with the default private runtime: select the host, confirm shared-kernel containers, and select Deploy or Export. Review was a separate navigation action. Advanced settings stayed collapsed. Both flows were checked at desktop and narrow widths.

| Check | Result |
| --- | --- |
| Real Helm render | Eight plans rendered for Azure and GCP: private Kubernetes containers, prepared Fast Sandbox microVMs, hosted-only Daytona and Freestyle, and explicit hosted overflow. |
| Keyboard and readiness | Chrome selected both cloud paths, opened review, downloaded each Helm archive and ran each CLI rollout through fixture cloud and Kubernetes commands. The review had no horizontal overflow at either width. |
| Runtime action | Each browser flow ran an exec command through a local Differently server using `devhost`, then verified sandbox deletion. |
| Provider settings | Tests covered connecting Daytona and Freestyle without enabling placement, explicit overflow and external-only routing on an existing control plane. |
| Errors and retry | Tests covered missing and signed-out CLIs, a kubeconfig pointed at the wrong cluster, a missing OpenSandbox runtime, and retry after partial deployment with the same credentials. |
| Cloud readiness steps | Tests covered a disabled Kubernetes Engine API, an unregistered AKS subscription, a missing GKE auth plugin, a cluster without a kubeconfig context and an empty project, the refusal of steps discovery did not offer and of invalid names, and a step run through the browser route. Against a real Google Cloud project with the API off and a real Azure subscription with no cluster, discovery explained the cause and offered the steps. Running them against a real cloud (enabling the API, creating and connecting a cluster) has not been done yet. |
| Create from the Azure portal | Tests covered the step offered without `az`, signed out or signed in while the setup file's cluster is missing, and gone once discovery lists it; the link, setup and steps through the status route; the release's checksums read once; a development build or an unreadable checksums file explained instead of a link; and the server refusing to run the step. No approval has run in a real Azure subscription. |
| Install OpenSandbox | Tests covered when the step is offered (a cluster without the Service, with Helm and kubectl present), the command order, reuse of an existing key, the key staying out of command lines, and deploy storing the installed key in the runtime Secret. `helm template` rendered the vendored charts with the wizard's values. Images came from Docker Hub with their digests, and the server read its key from the Secret. A live install has not run: on the machine used, Docker could not reach a registry, so no local cluster could start. Run `TestLiveInstallOpenSandbox` with `DIFFERENTLY_LIVE_OPENSANDBOX_CONTEXT` to install into a real cluster. OpenSandbox 1.2.0 lists Kubernetes up to 1.34 as compatible. The demo ran it on k3s 1.36. |
| Real cloud deployment via the wizard | Pending on an eligible AKS or GKE cluster. The separate workspace pilot used real Azure and GCP workers and verified real Daytona and Freestyle execution. Its verification record applies to workspace launch and recovery. |


## Use a newly installed deployment

After a successful browser deploy, the ready screen shows what was deployed and
whether the installed API answers. **Run a test sandbox** starts a short-lived
sandbox, reports the pool it ran on and deletes it. Copy the API URL and project
API key from **Connection**. The key is scoped to the application project and is available
during that wizard session. When the deployment only has a forwarded address,
keep the wizard open for local access. Remote clients need a reachable API
endpoint. An existing installation uses its current project key or lets you
create a key from deployment management.

**Open demo gallery** shows which examples can run on the deployment. Expand an
entry in **Ways to use Differently** for the CLI, application, agent and
OpenWork instructions. The connection examples use the API
address and accept the project key separately. For sandbox apps, **Open locally**
uses the CLI connection on this machine. **Publish link** is separate and
creates an expiring link. **Deploy OpenWork** is optional and opens a local
first-administrator session by default. See [Try a sandbox](demo-launcher.md)
and [OpenWork on Differently](openwork.md).

**Give your agent a browser** checks the project's configured template and
placement requirements before offering a screenshot prompt. The
[agent browser example](../../examples/agent-browser/README.md) shows how to
build and register the required template. Its first capture uses a local
fixture, so it works with outbound network access disabled.
