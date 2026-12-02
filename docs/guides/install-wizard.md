# Install Differently from the local wizard

Run `differently setup install`. The CLI opens a loopback-only browser session. Use the same session to deploy or download a pinned Helm configuration. The browser and the unattended CLI call the same plan and deployment code.

1. Choose where applications reach the API. Azure and Google Cloud can host the API and sandboxes together. Choose **Cloudflare** to deploy the public API as a Worker, then add an Azure or Google Cloud sandbox environment. The wizard shows cloud CLI identities, offers browser sign-in or sign-in again, and lists the destinations visible to those CLIs. Pick a deployment destination and a running GKE or AKS cluster with a matching kubeconfig context. Review shows the CLI account, destination ID, region and Kubernetes context. The selected CLI identity is used for cloud discovery. Helm uses the credentials in the matching kubeconfig context. Export remains available when you supply the destination, region and context for another machine.
2. The **Primary pool** defaults to the VM-backed Kubernetes workers in the Azure or Google Cloud environment you selected. This default uses an existing OpenSandbox runtime and asks you to confirm shared-kernel containers. For an isolated microVM, choose **Fast Sandbox microVMs** under **Additional settings** and enter a prepared template ID. Deploy checks that the selected workers advertise KVM. Daytona and Freestyle can also be the only pool on a new control plane. With a private primary, open **Add execution pool** to choose one optional hosted overflow pool. Overflow is off by default. Differently uses the hosted pool when no eligible private pool is ready and policy permits the placement. The review lists the primary and overflow pools.
3. Review the deployment. The default uses one control-plane pod, SQLite on one 10 GiB persistent claim, a maximum of three active sandboxes and a 900-second default TTL. It installs into the named namespace of an existing cluster. The plan lists expected resources, required Secrets and the commands it will use. Put node labels, a StorageClass, network ranges, an existing service account, TLS ingress and image overrides under **Additional settings**.

To add pools later, open **Manage and add pools**. For a second private Azure or Google Cloud OpenSandbox pool, export and apply additional pool configuration using the [project client setup](project-client.md#operator-setup). To connect Daytona or Freestyle later, open the installation wizard from local management and select **Existing control plane**. **Connect only** registers and verifies the provider with placement disabled. Choose **Allow overflow** or **Use this provider for new work** to change placement. Existing project and organization restrictions still apply.

The cloud path uses an existing AKS or GKE cluster, and the private-pool path requires an existing OpenSandbox runtime. The wizard lists what is missing before deploying. Deploy creates or reuses the claim and Secrets, then runs Helm upgrade or install and checks rollout readiness. If a run is interrupted, retry the same plan. Already-created credential Secrets are reused. Open management to inspect the readiness and pool limits through a private Kubernetes API forward. **Test sandbox** runs an exec command and waits for sandbox termination. AWS and on-premises remain coming soon.

### Cloudflare API domain

Choose a Cloudflare account and a public hostname in a zone you control, such as `api.example.com`. Provide a separate public HTTPS origin, such as `https://origin.example.com`, that reaches the Differently server in the selected Azure or Google Cloud cluster. Use Kubernetes ingress with a DNS record and TLS Secret, or configure an existing HTTPS tunnel to that service. Wrangler must be on PATH and authorized for the selected account and zone. The wizard installs the Helm control plane, compares the HTTPS origin's installation ID with the Kubernetes service, deploys the Worker and checks the public domain. Cloudflare VM sandbox execution remains unavailable.

With the Cloudflare CLI (`cf`) available and signed in with Zone Read access, the wizard lists active zones for the selected account. Select a zone and enter a subdomain to compose the public hostname. The full hostname appears in the reviewed plan and the Worker export. **Enter a hostname manually** also works when discovery is unavailable. Wrangler checks publishing permissions during deploy.

Give applications the public API URL and their own project-scoped keys. The Worker forwards the keys to the configured HTTPS origin and streams the API responses. The Kubernetes control plane owns placement, credentials and durable state. By default it runs as one pod and stores its records in SQLite on the selected cluster’s persistent volume. The Worker uses no Cloudflare database or storage binding. The Worker serves the API, version and schema. The [separate sandbox browser gateway](../../deploy/gateway/README.md) serves browser links for applications inside a sandbox.

A Cloudflare-native control plane would be a separate deployment mode. SQLite-backed Durable Objects are the better starting point for that mode because they provide transactional, strongly consistent per-installation storage and alarms for background reconciliation. D1 provides SQL through a Workers binding. Either option would require moving the Go control-plane behavior into a Workers-compatible runtime and proving admission, job retries, quotas, and workspace writer handoffs there. Sandbox execution would still use a separately configured provider. [Cloudflare storage options](https://developers.cloudflare.com/workers/platform/storage-options/)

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
| Real cloud deployment via the wizard | Pending on an eligible AKS or GKE cluster. The separate workspace pilot used real Azure and GCP workers and verified real Daytona and Freestyle execution. Its verification record applies to workspace launch and recovery. |


## Use a newly installed deployment

After a successful browser deploy, copy the API URL and project API key from the
ready screen. The key is scoped to the application project and is available
during that wizard session. When the deployment only has a forwarded address,
keep the wizard open for local access. Remote clients need a reachable API
endpoint. An existing installation uses its current project key or lets you
create a key from deployment management.

Use **Ways to use Differently** to open the sandbox demo gallery or expand the
OpenWork, CLI, application, and agent instructions. The gallery shows which
examples can run on the deployment. The connection examples use the API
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
