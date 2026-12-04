# Inspect a deployment from a fresh machine

Run `differently console` from any directory. The summary reads the connected Differently server. **Cloud resources** reads the local Azure, AWS and Google Cloud CLI sign-ins. Each works independently. You can start with an empty directory and add a configuration file when you want a baseline.

| Question | Where to look |
|---|---|
| Is my installation ready? | **Summary** shows service checks, pool health and capacity visible to the Differently key. |
| What are my sandboxes doing? | **Sandboxes**, **Live activity**, **Usage** and **Audit log** read the connected installation with the key's permissions. |
| What infrastructure belongs to my installation? | **Cloud resources** shows ownership evidence, resource type, location and the state reported by the cloud. **Scan coverage** lists each attempted subscription and project. |
| What differs from my configuration? | **Setup file** compares server settings. **Cloud resources → Compare a file** compares a cloud inventory definition with a new scan. |

## Inspect providers and environment services

**Summary** opens on two lists. **Connections** has one row per provider: Google Cloud, Azure, AWS, Kubernetes and the sandbox providers the server reports. Each row says **Connected**, **Sign-in needed**, **CLI not installed** or **Couldn’t verify access**, with a filled green dot only when the provider itself answered. An account selected in a local CLI is shown as information; **Check access** asks the provider. **Projects** has one card per project with what runs in it and the plans saved for it. One provider that cannot be reached does not hide the projects. Pool health, occupied slots and the service checks are under **Server and capacity**. **View setup steps** opens that provider's steps under its row: install the CLI, sign in (or select a cluster), and an answer from the provider itself. A step shows a green check when it is done, a hollow circle while it is still to do, and a triangle when it was tried and refused, with the reason and the next action beside it. **Check access** shows the same steps with what it found.

**New project**, and **Add to project** on a project’s page, open **Project setup**: a start, then provider, configuration and review. The start is a template (**Self-host OpenWork**, **Android sandboxes** or **Omarchy sandboxes**) or, without one, **Run sandboxes** or **Custom environment**. A sandbox template plans a cluster of its own with the sandbox runtime and records the Differently template by name, such as `gallery-android`, with what one sandbox asks for. It maps no image: none is published for either yet, so the plan says that, and nothing can start from the template until you add one. The OpenWork preset includes the OpenWork server and MySQL, with optional Redis. **Custom environment** lets you select MySQL, Redis or both for an existing or planned Kubernetes cluster. **Included in this plan** is read from the same manifest and chart the plan generates, and **Connection details** names which workload receives which reference, never a value. **Save plan** writes the setup file and a local Helm chart on this machine and records which project the plan belongs to; it deploys nothing and bills nothing. A setup file the console cannot tie to a project is listed apart under **Setup files on this machine**.

A saved plan reports three facts separately: that the plan is saved on this machine, whether Helm reports its release deployed, and how many replicas are ready in the cluster. What this machine cannot read is said as such; an expired cloud sign-in shows **Sign in** beside the plan. The plan has one next action: **Review infrastructure** when the cluster is still to be created, **Review services** once this machine has the cluster’s context. **Deploy services** installs the reviewed chart and waits for readiness. File paths, terminal commands and the setup file are under **Details**. MySQL requests a 10 GiB volume and has no automatic backups. Redis stores data in memory. Use the terminal command to apply a customized chart or upgrade an existing release.

Under **Environment services**, Summary lists releases configured in the open setup file and releases installed by the active provider setup session. **Configured cloud targets** identifies the destination in a saved setup file. Expand one to read Helm status and ready replica counts from its Kubernetes context. External and managed database connections appear as configured dependencies. Their provider-side health is outside the Kubernetes reading.

## Read a project

A project's page answers six questions for one environment: what the project is for, what you are configuring, what deploying creates or reuses, whether it is running, what it costs, and what happened. An environment is a plan saved for the project; with more than one, choose it beside the project's name, and the choice stays as you change tabs. The page reads the setup file, takes a read-only look at the cluster with your own `kubectl` and `helm`, and keeps a record beside the plan. A project has no description of its own on the server, so the summary at the top comes from the setup file alone.

**Overview** opens with the environment, the observed status, the estimated monthly cost and the latest deployment. **What you’re deploying** groups the plan's components by purpose (applications and APIs, sandboxes and execution pools, databases, caches, infrastructure) and shows only the groups the plan uses. Each component says what it does for the project, whether deploying creates it, runs it on shared infrastructure or connects to one that already exists, where it runs with its observed state, and what it adds to the month. Beside it are the consequences: how an application is reached and whether it has a public endpoint; whether a database is managed or in the cluster, where its data persists and whether backups are configured; whether a cache shares the cluster's compute or adds a managed-service charge; what starts a sandbox and that idle capacity is still billed. A detail that neither the plan nor the cluster can give is listed as **Not known**, by name. A managed service's own state is one: the page reads the cluster, not the cloud's service.

**Configuration** shows what the environment is set to and the setup file that holds it. For an application such as OpenWork it has the editor for the application’s settings: the questions its chart asks, how each need is supplied and where each Secret key comes from, with **Review** and **Apply**. This replaces the separate Applications page; a setup file no project owns has the same editor under **Settings**, **Installation**.

**Deployments** shows the environment, cloud and region, the last attempt with what Helm said, the running release, each component's readiness and the release's revisions. When an update fails, the last revision Helm still reports deployed stays in view as the running release.

**Health** says whether what runs in the cluster is healthy, under strain or failing, names the component or node that caused it, and gives one thing to do next. For each component that runs in the cluster it shows the CPU and memory in use against what its containers requested and their limits, the restarts and out-of-memory kills of the last day, and any pod that is waiting for a node with what the scheduler said. For the cluster it shows each node's CPU and memory in use against what the node can allocate, and any pressure condition the node reports. It reads all of this with four standard `kubectl` commands, the same on GKE, AKS and EKS: `kubectl top pods --containers`, `kubectl top nodes`, `kubectl get pods -o json` and `kubectl get nodes -o json`. Nothing it reads is stored, and only names, numbers, reasons and times are shown: a pod's environment is never read. **Check again** takes a new reading; the time of the last one is beside it.

The verdict follows one rule, shown under **How the verdict is decided**. Failing: a container is in a restart loop, or has restarted three or more times with the last restart in the last 24 hours, or a component has none of its replicas ready. Under strain: a container uses 90% or more of its memory or CPU limit, restarted or was killed for running out of memory in the last 24 hours, a pod is waiting for a node, a component has fewer replicas ready than it asks for, or a node uses 90% or more of what it can allocate, reports memory, disk or process pressure, or is not ready. Healthy: none of these, and every number could be read. Kubernetes keeps only the last stop of each container, so restarts are counted since the container's pod started and dated by the last one. A container with no request or limit says so and has no percentage.

`kubectl top` needs a metrics source in the cluster, the [Kubernetes Metrics Server](https://github.com/kubernetes-sigs/metrics-server). GKE and AKS install it with the cluster; EKS does not. When a cluster has none, the tab says so and how to add one, shows no usage figures, and its verdict is **Not fully measured**, never Healthy. Restarts, out-of-memory kills, pods waiting for a node and node conditions do not need it and are still read.

Health does not measure request latency or errors, and it does not read a managed database or cache, which runs outside the cluster. Those are in the cloud's own monitoring today: Cloud Monitoring on Google Cloud, Azure Monitor on Azure and Amazon CloudWatch on AWS. The sandbox runtime and its sandboxes run in namespaces of their own, so their pods are not listed; the nodes they run on are.

**Costs** shows the estimate of what is deployed, the estimate of the saved plan, and the difference. The deployed estimate is the plan as it was saved when the running revision was first seen from this machine. Each component has its quantity, rate and pricing basis; components that run on the cluster's nodes add nothing of their own, so shared infrastructure is counted once, under Compute. **The same plan on each cloud** puts Google Cloud, Azure and AWS side by side at their reference regions. A component with no reference price is named, and the total beside it is a subtotal of the known amounts. The rates and what they leave out are in [Estimate the monthly cost](infrastructure-file.md#estimate-the-monthly-cost).

**Activity & logs** keeps a timeline on this machine, in `.differently-activity.jsonl` beside the plan: each change to the plan with the component that changed and what it adds or removes per month, each revision Helm reports with its outcome, and a release that is gone. The record starts when the page first reads the environment; a deployment made earlier appears with the time Helm gives it. Open a component or a revision to read its recent Kubernetes events and the last 30 log lines of its workloads, each with its time and source. A failed revision opens on Helm's error, the warnings of the workloads that are not ready, and their logs. These are read from the cluster on request and never stored. When the cluster does not answer, the page says why and shows the last observation that did.

## Find resources without a repository

Use the cloud account you normally use for operations. Azure discovery uses the enabled subscriptions visible to `az account list`. AWS discovery uses the account of the AWS CLI's current credentials, in every region the account has enabled; run it again with `AWS_PROFILE` set to scan another account. Google discovery uses the active projects visible to `gcloud projects list`. For a new session, sign in to the relevant provider with `az login`, `aws configure` or `aws sso login`, or `gcloud auth login`.

```sh
differently cloud inventory
differently cloud inventory -o json
```

Use `managed-by=differently` and a stable `differently-installation` identifier such as `sandbox-eu` on dedicated resources. Either the ownership marker or the installation identifier identifies a resource. On Azure, a tagged **dedicated resource group** also identifies resources inside it. Tag individual resources in a shared group. On AWS, use resource tags; tag keys are case-sensitive there. On Google Cloud, use resource labels where the service supports them. The cloud retains these markers across workstation changes.

The scan also recognizes the Azure sandbox adapter’s `dly-installation` label when the provider exposes it as a resource tag. The Google sandbox adapter’s `dly:<installation>:<sandbox>` display names are candidates when indexed. Sandbox runtime records are available through the connected Differently server.

Older names such as `differently`, `differently-*` and `dly-*` appear under **Possible matches**. Review their ownership before tagging them. An unmarked resource with an unrelated name needs an operator to identify it. Access to the scan does not establish permission to change a resource.

AWS reads the Resource Groups Tagging API in each enabled region, so it needs `ec2:DescribeRegions` and `tag:GetResources`. It finds tagged resources only, so AWS adds nothing to **Possible matches**, and the tagging API reports no state. Global resources such as IAM roles are listed once, with the location `global`. Azure reads Resource Manager inventory and provisioning state. For visible Key Vaults it also lists secret metadata using separate data-plane permissions. Google searches the resource types indexed by Cloud Asset Inventory and uses each scanned project for the request. A cloud may omit a state, restrict visible resources or take time to reflect a change. The coverage row reports an unsuccessful or partial request. [Azure resource inventory](https://learn.microsoft.com/en-us/rest/api/resources/resources/list?view=rest-resources-2021-04-01) · [AWS Resource Groups Tagging API](https://docs.aws.amazon.com/resourcegroupstagging/latest/APIReference/API_GetResources.html) · [Cloud Asset Inventory search and permissions](https://docs.cloud.google.com/asset-inventory/docs/search-resources)

## Capture and compare configuration

For Differently placement, start with a new file in any directory. An operator can download the same YAML under **Setup file**.

```sh
differently setup export > placement.yaml
differently diff -f placement.yaml
```

The export covers pool placement settings, templates and global placement policy. Backend connection configuration, credentials and tenancy are outside this starter file. Edit it and run the diff again. The existing setup workflow can apply the reviewed changes. [Setup file guide](setup-file.md)

For cloud infrastructure, download the definition under **Cloud resources**, or use the CLI. Pick a new filename for each baseline you want to retain.

```sh
differently cloud inventory --export > cloud-baseline.json
differently cloud inventory --compare cloud-baseline.json
```

The versioned JSON contains scan coverage and the cloud, scope, ID, type, region, installation and reported state of identified resources. Name-only candidates are excluded. You can edit this file or keep it in source control. Omit an optional field such as `state` to leave it out of comparison. The report distinguishes changed, remote-only, no longer discovered, and unverified resources. Recheck incomplete scopes before interpreting an absence. Cloud comparison is read-only and covers these inventory fields.

## Publish a secret to several clouds

In **Cloud secrets**, enter the name and value, select any of **Azure Key Vault**, **AWS Secrets Manager** and **Google Secret Manager**, and fill in the destinations. You can also expand a resource in the inventory and choose **Use as secret destination**. Each submission creates a version at each selected destination. Run it again when you rotate the value.

```sh
differently cloud secrets publish sandbox-api-key \
  --azure-subscription "$AZURE_SUBSCRIPTION_ID" --azure-vault "$AZURE_VAULT" \
  --aws-account "$AWS_ACCOUNT_ID" --aws-region us-east-2 \
  --gcp-project "$GCP_PROJECT" --from-file ./sandbox-api-key.txt
```

The CLI also accepts UTF-8 input from a pipe. It preserves whitespace, including trailing newlines. The browser's password field masks ordinary values and offers visible multiline entry when needed. The CLI passes the value directly to the provider APIs and returns per-destination receipts. A failed destination can be retried independently. For an **Unconfirmed** receipt, check the provider's version history before submitting again.

Azure publishing verifies the public-cloud vault in the explicit subscription and needs permission to set a secret. AWS publishing checks that the AWS CLI is signed in to the named account, then signs the Secrets Manager requests with the CLI's credentials (`aws configure export-credentials`, AWS CLI 2.9 or later), so the value never appears in a command line. It needs `secretsmanager:PutSecretValue` and, for a new secret, `secretsmanager:CreateSecret` and `secretsmanager:TagResource`. A new AWS secret uses the account's default `aws/secretsmanager` key and is tagged `managed-by=differently`; create it beforehand to choose a KMS key or replicas. Google publishing needs permission to add a version and, for a new secret, to create it. New Google secrets use automatic replication. Pre-create a Google secret with the required replication policy when location matters. Differently marks Azure secret versions and newly created AWS and Google secrets for discovery. Publishing to an existing AWS or Google secret preserves its metadata. The selected clouds retain their own copies and access policies. Future rotations are explicit publications. [Azure Set Secret](https://learn.microsoft.com/en-us/rest/api/keyvault/secrets/set-secret/set-secret?view=rest-keyvault-secrets-2025-07-01) · [AWS PutSecretValue](https://docs.aws.amazon.com/secretsmanager/latest/apireference/API_PutSecretValue.html) · [Google Secret Manager versions](https://docs.cloud.google.com/secret-manager/docs/reference/rest/v1/projects.secrets/addVersion)
