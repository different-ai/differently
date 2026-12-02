# Install Differently from the local wizard

Run `differently setup install`. The CLI opens a loopback-only browser session. Use the same session to deploy or download a pinned Helm configuration. The browser and the unattended CLI call the same plan and deployment code.

1. Choose Google Cloud or Azure. The wizard shows the cloud CLI account, offers browser sign-in or sign-in again, and lists the Google Cloud projects or Azure subscriptions available through that CLI. Google Cloud also lets you choose a different account already signed in to gcloud. Pick the deployment destination, then choose a running GKE or AKS cluster with a matching kubeconfig context. Review shows the CLI account, destination ID, region and Kubernetes context. The selected CLI identity is used for cloud discovery. Helm uses the credentials in the matching kubeconfig context. Export remains available when you supply the destination, region and context for another machine.
2. The **Primary pool** defaults to the VM-backed Kubernetes workers in the Azure or Google Cloud environment you selected. This default uses an existing OpenSandbox runtime and asks you to confirm shared-kernel containers. For an isolated microVM, choose **Fast Sandbox microVMs** under **Additional settings** and enter a prepared template ID. Deploy checks that the selected workers advertise KVM. Daytona and Freestyle can also be the only pool on a new control plane. With a private primary, open **Add execution pool** to choose one optional hosted overflow pool. Overflow is off by default. Differently uses the hosted pool when no eligible private pool is ready and policy permits the placement. The review lists the primary and overflow pools.
3. Review the deployment. The default uses one control-plane pod, SQLite on one 10 GiB persistent claim, a maximum of three active sandboxes and a 900-second default TTL. It installs into the named namespace of an existing cluster. The plan lists expected resources, required Secrets and the commands it will use. Put node labels, a StorageClass, network ranges, an existing service account, TLS ingress and image overrides under **Additional settings**.

To add pools later, open **Manage and add pools**. For a second private Azure or Google Cloud OpenSandbox pool, export and apply additional pool configuration using the [project client setup](project-client.md#operator-setup). To connect Daytona or Freestyle later, open the installation wizard from local management and select **Existing control plane**. **Connect only** registers and verifies the provider with placement disabled. Choose **Allow overflow** or **Use this provider for new work** to change placement. Existing project and organization restrictions still apply.

The cloud path uses an existing AKS or GKE cluster, and the private-pool path requires an existing OpenSandbox runtime. The wizard lists what is missing before deploying. Deploy creates or reuses the claim and Secrets, then runs Helm upgrade or install and checks rollout readiness. If a run is interrupted, retry the same plan. Already-created credential Secrets are reused. Open management to inspect the readiness and pool limits through a private Kubernetes API forward. **Test sandbox** runs an exec command and waits for sandbox termination. AWS and on-premises are coming soon. Cloudflare VM sandbox execution is unsupported. Its card explains that a separate VM sandbox environment is required and offers no Cloudflare deployment action.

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
