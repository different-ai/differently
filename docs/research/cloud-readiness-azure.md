# Azure readiness for the first real run (2026-12-02)

Question: what, specific to Azure, would make the first real run of a
cluster, a managed MySQL 8.4, a managed Redis and their state fail, before
anyone spends money? This page lists what was found, how each finding was
checked, and the checklist to go through before that run.

It reviews the design for need recipes
([PR 247](https://github.com/different-ai/differently/pull/247)) and the
cloud integration standards review
([PR 246](https://github.com/different-ai/differently/pull/246)), the
Azure code on `pre-release` (`cmd/differently/infra_render.go`,
`install_cluster.go`, `internal/cloudadmin`), and the needs engine as it
stood on its branch (`internal/needs`, AWS only so far). **Nothing here was
run against Azure.** No resource was created and no account was used.

**Updated the same day, after the Azure code merged.** Azure clusters are
now created with the installed OpenTofu or Terraform
([PR 268](https://github.com/different-ai/differently/pull/268)); the ARM
template and `cloud render --format terraform` are gone. The MySQL recipe
for Azure merged too. Both took most of what this page asked for.
[What the merged code settles and what it adds](#after-the-azure-code-merged)
lists which findings are closed and six new ones; the rest of the page
describes the code as it stood before, and says so where that matters.

Legend, on every finding:

- **Run**: confirmed by `init` and `validate` with both OpenTofu 1.13.11 and
  Terraform 1.17.3 on a minimal configuration, each tool in its own folder,
  or by reading the provider's schema from that run. These need no
  credentials. `validate` checks names and types; it does not check a SKU
  name, a version string or anything Azure decides.
- **Docs**: read on the provider's, the module's or Microsoft's current page,
  linked.
- **Unconfirmed**: neither. Treat it as a question the first run answers.

No linter (`tflint`, `trivy`, `checkov`) was installed. The two tools agree
on every configuration and differ in four places around state, listed under
[where the two tools differ](#where-the-two-tools-differ). Versions at the time: `hashicorp/azurerm` 5.15.0 (the last 4.x is
4.81.0), `Azure/azapi` 2.14.0, `hashicorp/random` 3.9.1,
`Azure/avm-res-dbformysql-flexibleserver` 0.1.9,
`Azure/avm-res-cache-redisenterprise` 0.3.0.

## Short answer

Nothing found says Azure cannot work, and the files that exist today are
valid: the rendered cluster passes `init` and `validate` on `azurerm` 5.15.0
and a MySQL recipe passes on the Azure Verified Module with `azurerm` 4.81.0.
But a first run as designed would fail or produce the wrong thing in eleven
places, and five more depend on the subscription. The largest:

- The Redis module the design names cannot turn access keys on, so the
  application could not sign in to the cache it creates.
- The cluster has no virtual network of its own, so a private endpoint for
  MySQL or Redis has no supported place to go.
- The engine's state bucket name is not a valid storage account name, and
  state needs a data role that Owner does not include.
- The MySQL module's defaults (geo-redundant backups, zone-redundant
  availability, a maintenance window) and the design's SKU names would be
  refused or cost more than intended.
- `azurerm` 5 no longer registers resource providers, so a new subscription
  stops at the first resource.
- Contributor is not enough to apply, and a person who signed in without MFA
  gets a plan that works and an apply that does not.

The provider conflict between the cluster and the MySQL module is confirmed
by a run, and is not a problem once the cluster and a stack's needs stay
separate configurations, which the engine's design already does.

## Findings by severity

Each links to its section. "Fails" means the first run stops with an error;
"wrong" means it finishes and the result does not work.

### Would fail or give a wrong result on any subscription

| # | Finding | Effect | Checked | Owner |
|---|---|---|---|---|
| 1 | The Redis module (`avm-res-cache-redisenterprise` 0.3.0) has no input for access keys; Azure's default is Entra ID only. [Redis](#redis) | Wrong: the cache refuses the application's password | Run (module source), Docs (default) | Needs engine |
| 2 | The cluster has no network of its own; AKS's network in the node resource group must not be modified. [Clusters](#clusters) | No supported place for a private endpoint; existing clusters must be created again | Docs | Cluster definition |
| 3 | `StateBucket()` is not a valid storage account name. [State](#the-state-account) | Fails at `init` on OpenTofu, and later at Azure on Terraform, which does not check the name | Run | Needs engine |
| 4 | State with shared keys off needs `Storage Blob Data Contributor`, and the assignment takes minutes. [State](#the-state-account) | Fails at the first `init` with `AuthorizationPermissionMismatch` | Docs | Needs engine |
| 5 | The MySQL module defaults to geo-redundant backups, zone-redundant availability and a maintenance window. [MySQL](#inputs-the-recipe-must-set-against-the-modules-defaults) | Fails on a Burstable size; costs double backup storage otherwise | Run (defaults), Docs (effect) | Needs engine |
| 6 | The design's MySQL sizes lack the tier prefix (`Standard_B2s` for `B_Standard_B2s`). [MySQL](#inputs-the-recipe-must-set-against-the-modules-defaults) | Fails at apply; `validate` passes | Run (`validate` passes), Docs (format) | Needs engine |
| 7 | `azurerm` 5 registers no resource provider; the rendered file says it does. [Clusters](#clusters) | Fails with `MissingSubscriptionRegistration` on a new subscription | Docs | Cluster definition |
| 8 | Contributor cannot create the lock or a role assignment. [Roles](#roles) | Fails part-way, after the server exists | Docs | Both |
| 9 | The cluster and the MySQL module cannot share a configuration (`azurerm` 5 against below 5). [MySQL](#the-provider-conflict-and-keeping-the-two-apart) | Fails at `init` if combined | Run | Both: keep them apart |
| 10 | A private DNS zone created in each stack's configuration. [Helm and Kubernetes](#helm-and-kubernetes-on-aks) | The second stack on a cluster fails | Docs (one zone of a name per resource group) | Needs engine |
| 11 | Server and cache names are global or regional DNS names; `resourceName()` has nothing unique in it. [MySQL](#what-azure-decides-that-no-check-here-can-see) | Fails with a name conflict for a common installation name | Docs | Needs engine |

### Depend on the subscription, the region or the person

| # | Finding | Effect | Checked |
|---|---|---|---|
| 12 | A user who signed in without MFA. [Signing in](#signing-in) | The plan passes and the apply fails | Docs |
| 13 | Region access for MySQL Flexible Server, and by one report for Redis. | Fails at creation in a restricted region | Docs, and seen for PostgreSQL in Differently's own VM install |
| 14 | vCPU quota: 8 of a new subscription's 10. [Clusters](#clusters) | Creation fits; the first upgrade fails | Docs, and the VM install |
| 15 | Zone-redundant availability needs zone capacity for the subscription. | `production` fails where `small` works | Docs |
| 16 | A GitHub repository created or renamed after 15 July 2026 sends a new subject. [Signing in](#signing-in) | The pipeline's sign-in fails with `AADSTS700213` | Docs |

### Works, and should be decided or tidied

| # | Finding | Checked |
|---|---|---|
| 17 | `EnterpriseCluster` refuses scripts, transactions and most commands across slots; `NoCluster` does not. Permanent once created. [Redis](#enterprisecluster-is-not-the-same-as-one-plain-redis) | Docs |
| 18 | The OIDC issuer is on in the rendered Terraform and off in the ARM template and `az aks create`; workload identity is off in all three. [Clusters](#clusters) | Docs |
| 19 | No Kubernetes version is pinned. | Docs |
| 20 | The lock that protects MySQL also blocks `destroy` and replacing the private endpoint. | Docs |
| 21 | No ingress controller on the cluster, and NGINX on AKS is at the end of its support. [Helm and Kubernetes](#helm-and-kubernetes-on-aks) | Docs |
| 22 | `az redisenterprise` is an extension marked preview. [Redis](#reading-the-keys-backups) | Docs |
| 23 | With no `az` session OpenTofu's backend names every sign-in method but `az login`. | Run |
| 25 | A lock file written by one tool pins nothing for the other. [Where the two tools differ](#where-the-two-tools-differ) | Run |
| 24 | `azure/login@v2` in the GitHub Actions kit; v3 is current. | Docs |

### After the Azure code merged

Read on `pre-release` at `9904057`: `cmd/differently/infra_render.go` and
`infra_terraform.go`, `internal/tfrun`, `internal/needs/recipe_mysql_azure.go`
and `internal/needs/state.go`. The committed cluster
(`examples/infrastructure/infra/azure/main.tf`, `azurerm` 5.15.0) and the
committed MySQL configuration
(`internal/needs/testdata/mysql-azure-production/main.tf`, `azurerm` 4.81.0,
`azapi` 2.14.0) both pass `init` and `validate` on OpenTofu and on Terraform
(**Run**).

Closed by the merged code:

- **2**: the cluster has its own network (`10.224.0.0/12`) with a `nodes`
  and a `private-endpoints` subnet, and a user-assigned identity with
  Network Contributor on it.
- **3**, **11**: the state account's name is `dfy` and 21 hexadecimal
  characters, and the server's name ends in a hash of the subscription.
- **5**, **6**: the recipe sets the tier prefix, turns geo-redundant backups
  off, and leaves availability and the maintenance window out on a
  Burstable size.
- **7**: the cluster's provider block sets
  `resource_provider_registrations = "none"` and `cloud apply` runs
  `az provider register` first, for the five providers a cluster needs.
- **9**: the cluster and each stack's needs are separate configurations
  with separate state.
- **18**: the OIDC issuer and workload identity are both on in the cluster
  Terraform creates.

Still open: **1** (no Redis recipe for Azure exists yet), **4** in a new
form (26 below), **8**, **10** (27 below), **19**, and everything under
"depend on the subscription".

New, from reading the merged code. None was run against Azure; "Docs" is
Microsoft's statement that a role assignment can take up to ten minutes to
apply
([troubleshooting](https://learn.microsoft.com/en-us/azure/role-based-access-control/troubleshooting#symptom---role-assignment-changes-are-not-being-detected)).

| # | Finding | Effect | Checked | Owner |
|---|---|---|---|---|
| 26 | `internal/tfrun/state.go` creates the state container with `az storage container create --auth-mode login`, a data call, one step after it assigns `Storage Blob Data Contributor`. `internal/needs/state.go` uses `az storage container-rm create`, a management call that needs no data role. | The first `cloud apply` on a new target is likely to stop at the container with a permission error; the same run a few minutes later passes. `init` right after can stop the same way, and `tfrun` then says to wait and run again | Code read, Docs | Cluster |
| 27 | Nothing fills `Network.PrivateDNSZones`, so every stack's configuration creates `privatelink.mysql.database.azure.com` in the target's resource group. | The second stack with a database on one target fails: the zone exists. Finding 10, still open | Code read, Docs | Needs engine |
| 28 | The password goes to two places from one value that is new on every run: the server (`administrator_password_wo`, version 1) and the Key Vault secret (`value_wo`, version 1). The secret waits for a role assignment made in the same run; the server does not wait for the secret. | If the secret's write is refused because the role has not applied yet, the server is created with one password and the next run writes another to the vault. Neither version changes, so nothing corrects it: the application gets a password the server refuses | Code read, Docs | Needs engine |
| 29 | `Microsoft.DBforMySQL` and `Microsoft.KeyVault` are registered nowhere: the needs' provider block sets `resource_provider_registrations = "none"`, and `infraAKSProviders` holds the cluster's five. | Fails with `MissingSubscriptionRegistration` on a subscription that never used them | Code read | Needs engine |
| 30 | Both state paths pass `--assignee-principal-type User` and the signed-in user's ID. | A pipeline's service principal cannot create the state; a person has to run the first apply of each target and stack, or grant the role beforehand | Code read | Both |
| 31 | The cluster's comment says "Azure upgrades the Kubernetes version", and `ignore_changes` covers it, but no `automatic_upgrade_channel` is set, so nothing upgrades it. | The cluster stays on the version of its creation day until it leaves support. Finding 19 | Code read, Run (`validate` accepts the argument) | Cluster |

**Since that read** (`pre-release` at `de67562`, a few hours later; read,
not run against Azure):

- **27**: the cluster now creates the zone, links it to its network and
  gives its ID as an output
  ([PR 282](https://github.com/different-ai/differently/pull/282)). A
  stack still creates its own when no ID reaches the recipe, as on a
  cluster made by `az aks create`.
- **28**, **29**: fixed in
  [PR 286](https://github.com/different-ai/differently/pull/286). The
  secret waits on a `time_sleep` after the role assignment, the server
  depends on the secret, and the engine runs `az provider register` for
  the namespaces each recipe lists.
- **26**, **31**, and **30** for a service principal that can read the
  directory: fixed in
  [PR 292](https://github.com/different-ai/differently/pull/292), open
  when this was written. It also retries the first `init` of a state made
  in the same run.

For 28, the smallest change that removes the wrong result: make the server
depend on the secret, so a refused write leaves no server behind and the
next run sets one new value in both places. A wait after the role
assignment (`time_sleep`; the module already brings the `time` provider)
makes the first run pass instead of the second.

Smaller: the Key Vault has `purge_protection_enabled = false` and seven
days of soft delete, so a stack destroyed and created again within a week
depends on the provider recovering or purging the old vault, which needs
its own permission; the state account has blob versioning and no soft
delete for the container.

## Clusters

### What Differently rendered before PR 268

This table describes the three ways a cluster was created when this page
was first written. Today there are two: `az aks create` from the install
wizard and `cloud apply --add-only`, unchanged from the first column, and
the Terraform that `cloud apply` writes and applies, which now has its own
network, a user-assigned identity, the OIDC issuer and workload identity
on, and provider registration by `az provider register` beforehand. A
cluster made by `az aks create` therefore still has no subnet for a
private endpoint, and the MySQL recipe cannot be used with it.

One cluster was described three times, and the three did not create the
same cluster:

| | `az aks create` (install wizard, `install_cluster.go`) | ARM template (`cloud apply`, `renderARM`) | Terraform (`cloud render --format terraform`, `renderAKS`) |
|---|---|---|---|
| Kubernetes version | Not set: the default of the day, 1.36 today | Not set | Not set |
| Network | Azure CNI overlay, Cilium, in a network AKS creates | Same | Same |
| Identity | System-assigned | System-assigned | System-assigned |
| OIDC issuer | Off | Off | **On**: `azurerm` 5 turned the default to `true`, and it cannot be turned off again |
| Workload identity | Off | Off | Off |
| Resource providers | Registers `Microsoft.ContainerService` first | Azure registers the ones named in a template by itself | **Nothing registers them** (below) |

The rendered Terraform passes `init` and `validate` on `azurerm` 5.15.0
(**Run**). The ARM API version it uses, `2026-07-01`, exists as a stable
version ([template reference](https://learn.microsoft.com/en-us/azure/templates/microsoft.containerservice/managedclusters),
**Docs**).

### What would fail or mislead, and what the Terraform replacement must get right

Items 1 to 4 are done in the Terraform that `cloud apply` now writes, and
still hold for `az aks create`. Items 5 to 9 stand.

1. **The cluster has no network of its own, so a managed need has nowhere
   to go.** A database or cache with a private endpoint needs a subnet in
   the cluster's virtual network. The cluster as rendered lives in a network
   AKS creates inside the node resource group (`MC_...`), and Microsoft
   calls changing anything there unsupported: "Modifying any resource under
   the node resource group in the AKS cluster is an unsupported action and
   will cause cluster operation failures"
   ([AKS FAQ](https://learn.microsoft.com/en-us/azure/aks/faq), **Docs**).
   A cluster cannot be moved to another network afterwards. So the cluster
   definition must own a virtual network with a subnet for the nodes
   (`default_node_pool.vnet_subnet_id`) and a second subnet for private
   endpoints, and hand both IDs to the needs engine. Every cluster created
   before that change has to be created again before it can take a managed
   need. This is the largest Azure item on this page.
2. **With its own network, the cluster's identity must be user-assigned.**
   The identity needs Network Contributor on the subnet before the cluster
   exists, which a system-assigned identity cannot have. Microsoft
   recommends a user-assigned identity for the control plane in this case
   ([managed identities](https://learn.microsoft.com/en-us/azure/aks/use-managed-identity),
   **Docs**). The person or pipeline applying then needs a role that may
   assign roles, on top of Contributor (see [state and access](#state-and-access)).
3. **`azurerm` 5 registers no resource provider.** The rendered file says
   "The provider registers Microsoft.ContainerService". From 5.0,
   `resource_provider_registrations` "now defaults to `none`"
   ([5.0 upgrade guide](https://github.com/hashicorp/terraform-provider-azurerm/blob/main/website/docs/guides/5.0-upgrade-guide.html.markdown),
   **Docs**). On a new subscription the apply stops with
   `MissingSubscriptionRegistration`. Either register the namespaces with
   `az provider register` before the first run (the checklist below), which
   keeps the generated file free of side effects, or set
   `resource_provider_registrations = "extended"`, which covers
   `Microsoft.ContainerService`, `Microsoft.Cache` and `Microsoft.DBforMySQL`.
   The comment should go either way.
4. **Workload identity is off everywhere, and the OIDC issuer is off in two
   of three paths.** `setup workspace-storage` plans to "Federate the
   cluster's OIDC issuer" (`internal/cloudadmin/workspace_azure.go:158`),
   and External Secrets with a Key Vault needs the same. Set
   `oidc_issuer_enabled = true` and `workload_identity_enabled = true` in
   all three, or the first federated credential has no issuer to name. Both
   can be turned on later without a new cluster
   ([deploy workload identity](https://learn.microsoft.com/en-us/azure/aks/workload-identity-deploy-cluster),
   **Docs**).
5. **The Kubernetes version is not pinned.** A cluster made today is 1.36; a
   cluster made from the same file in March is something else, with another
   node image. Supported today: 1.35, 1.36, 1.37
   ([versions](https://learn.microsoft.com/en-us/azure/aks/supported-kubernetes-versions),
   **Docs**). Write a minor version (`"1.36"` is accepted), choose an
   `automatic_upgrade_channel`, and decide which of the two owns upgrades;
   with a channel set, `kubernetes_version` needs `ignore_changes` or every
   plan after an upgrade proposes a downgrade. That last point is the usual
   practice and is **unconfirmed** on the provider's page.
6. **Quota.** Two `Standard_D4s_v5` nodes are 8 vCPUs. A new subscription
   allowed 10 regional vCPUs when Differently's VM install was verified
   ([Azure on VMs](../deploy/azure-vms.md)). The create fits; the first
   node-image or version upgrade adds a surge node, needs 12, and fails
   with `OperationNotAllowed`. Raise the regional and the `DSv5` family
   quota to at least 16 before the run.
7. **Node size details.** `Standard_D4s_v5` is still offered and gets a
   managed OS disk; it cannot have an ephemeral one
   ([Dsv5](https://learn.microsoft.com/en-us/azure/virtual-machines/sizes/general-purpose/dsv5-series)).
   Changing `vm_size` later fails unless
   `default_node_pool.temporary_name_for_rotation` is set, so set it from
   the start. Two nodes is the minimum for a system pool; three is what
   Microsoft recommends.
8. **Cilium policies and DNS on 1.37.** From 1.37 AKS turns LocalDNS on, and
   a Cilium network policy that restricts egress must allow port 53 to
   `169.254.10.0/24`
   ([Azure CNI powered by Cilium](https://learn.microsoft.com/en-us/azure/aks/azure-cni-powered-by-cilium),
   **Docs**). The sandbox egress policies have not been tried on 1.37.
9. **Smaller.** `sku_tier` defaults to `Free`, with no SLA. Local accounts
   stay on, so `az aks get-credentials` works without `kubelogin`; the
   GitHub Actions kit runs `kubelogin convert-kubeconfig -l azurecli`, which
   assumes Entra sign-in on the cluster and an `az` token that lasts the
   whole job.

A cluster definition with its own network, two subnets, a user-assigned
identity with its role, the OIDC issuer and workload identity passes
`validate` on `azurerm` 5.15.0 (**Run**); it is the shape recommended here,
not a tested cluster.

## MySQL 8.4

Azure Database for MySQL Flexible Server, through
`Azure/avm-res-dbformysql-flexibleserver` 0.1.9. A body with the recipe's
`production` values passes `validate` on OpenTofu 1.13.11 with `azurerm`
4.81.0 (**Run**), including an `ephemeral "random_password"` passed to
`administrator_password_wo`.

### The provider conflict, and keeping the two apart

**Run.** One configuration that holds `azurerm ~> 5.0` (what
`differently cloud render` writes for the cluster) and the MySQL module
fails at `init`:

```text
Could not resolve provider hashicorp/azurerm: no available releases match the
given constraints >= 4.55.0, ~> 5.0, < 5.0.0
```

The module's own constraint is `>= 4.55.0, < 5.0.0`. 4.55.0 is also the
first release that accepts `version = "8.4"`
([changelog](https://github.com/hashicorp/terraform-provider-azurerm/blob/main/CHANGELOG-v4.md),
**Docs**).

The cleanest separation is the one the engine already has: a stack's needs
are their own configuration with their own state object
(`stacks/<stack>/needs.tfstate`), and the cluster is never in it. On Azure
that configuration pins `azurerm` to 4.x (`~> 4.55` resolves to 4.81.0)
together with `azapi ~> 2.12`. Three rules keep it clean:

- The needs configuration takes the cluster's network as plain inputs: the
  resource group's name, the virtual network's ID and the ID of the subnet
  for private endpoints. No data source on the cluster and no
  `terraform_remote_state`, so neither configuration needs the other's
  provider.
- MySQL (`azurerm` 4.x) and Redis (`azapi` only, see below) can share one
  configuration per stack. Only the cluster must stay apart.
- Pin exact versions and commit to them in the lock file. `azurerm` 4.x gets
  no new features (4.81.0 is from July 2026), so the pin will not move by
  itself; when the module accepts 5.x, raise both in one change.

### Inputs the recipe must set, against the module's defaults

Read from the module's source at 0.1.9 (**Run** for names and types,
**Docs** for what Azure does with them).

| Input | Set it to | Why |
|---|---|---|
| `sku_name` | `B_Standard_B2s`, `GP_Standard_D2ads_v5`, `GP_Standard_D4ads_v5` | The tier prefix is part of the name ([provider](https://github.com/hashicorp/terraform-provider-azurerm/blob/main/website/docs/r/mysql_flexible_server.html.markdown)). The design's size table has the bare VM names. `validate` accepts a bare name; only apply refuses it. |
| `mysql_version` | `"8.4"` | The default is null, which leaves the version to Azure. The provider accepts `5.7`, `8.0.21` and `8.4`. |
| `geo_redundant_backup_enabled` | `false` | **The module's default is `true`.** It doubles backup storage, works only in paired regions, and is creation only on a server with zone-redundant availability ([backup](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-backup-restore)). |
| `high_availability` | `null` when off, `{ mode = "ZoneRedundant" }` when on | **The module's default is `ZoneRedundant`.** A Burstable size refuses it ([availability](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-high-availability)). |
| `maintenance_window` | `null` on Burstable, `{ day_of_week = "0", start_hour = 3, start_minute = 0 }` otherwise | **The module's default sets day 0.** Burstable has had no custom window since August 2024 ([maintenance](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-maintenance)). `day_of_week` is a string in the module and a number in the provider. |
| `storage` | `{ auto_grow_enabled = true, size_gb = N, io_scaling_enabled = true }` | Autogrow must stay on with high availability. `io_scaling_enabled` is off by default in the provider and on by default in `az`; choose one. |
| `backup_retention_days` | 1 to 35 | Default 7. |
| `public_network_access` | `"Disabled"` | Already the module's default. |
| `private_endpoints` | `{ cluster = { subnet_resource_id = ..., private_dns_zone_resource_ids = [...] } }` | The module creates the endpoint (group `mysqlServer`) and the zone group that writes the DNS record. |
| `lock` | `{ kind = "CanNotDelete" }` when `deletionProtection` is on | The server has no deletion protection of its own; Microsoft recommends a lock ([locks](https://learn.microsoft.com/en-us/azure/azure-resource-manager/management/lock-resources)). |
| `administrator_login` | not `admin`, `administrator`, `root`, `guest`, `sa`, `public` or `azure_superuser`; at most 32 characters | Reserved names ([quickstart](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/quickstart-create-server-portal)). It cannot be changed later. |
| `administrator_password_wo`, `administrator_password_wo_version` | an ephemeral value, and a version number | Both are needed; raising the version rotates. The password needs 8 to 128 characters from three of four classes, so generate it with `min_lower`, `min_upper` and `min_numeric`. |
| `enable_telemetry` | `false` | The default sends Microsoft a telemetry deployment. |

The module returns only `resource_fqdn`, `resource_id` and `resource_name`.

### What Azure decides that no check here can see

- **The region may refuse the subscription.** New and sponsored
  subscriptions are refused in some regions ("Provisioning in the requested
  region isn't supported", "The region is restricted";
  [capacity errors](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/resolve-capacity-errors),
  **Docs**). Differently's own verified install on VMs hit the same thing
  for PostgreSQL in `eastus` ([Azure on VMs](../deploy/azure-vms.md)), and a
  community report from September 2026 describes East US refusing MySQL for
  capacity. Check before the run with
  `az mysql flexible-server list-skus --location <region>`; an empty or
  restricted answer means another region, or a support request for region
  access.
- **Zone-redundant availability is creation only**, needs a region with
  zones, and zone capacity depends on the subscription. A restored server
  comes back without it. The design already says changing it replaces the
  server.
- **Private access is a one-way choice.** A private endpoint works only on a
  server created in public-access mode with no delegated subnet, which is
  what the module does when `delegated_subnet_id` is null. A server created
  with a delegated subnet cannot be moved
  ([networking](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-networking)).
  That `public_network_access = "Disabled"` is accepted at creation through
  the API, and not only in the portal, is **unconfirmed**.
- **The lock blocks removal in more places than the server.** A
  `CanNotDelete` lock is inherited by child resources, so `destroy`,
  replacing the private endpoint connection and deleting the resource group
  all fail until the lock is removed. `deletionProtection: false` must be
  applied first, as its own step, the way the cluster's
  `deletion_protection` is on Google Cloud.
- **Order on removal.** Microsoft says to delete the private endpoint before
  the server, or the delete may fail with an internal error
  ([private link](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-networking-private-link)).
  The module's dependency order does that.
- **Minimum storage.** The service page and the provider say 20 GiB; the
  `az` reference says 32. If 20 is refused at creation, that is why.
- **`tls_version`.** The parameter exists and needs a restart; the literal
  value (`TLSv1.2,TLSv1.3`) is on no page that was read. Microsoft's advice
  is to leave it unset: TLS 1.0 and 1.1 are already gone and
  `require_secure_transport` is on by default
  ([TLS](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/security-tls)).
  Leaving it out removes one way to fail.
- **Names are global.** The server's name is its DNS name
  (`<name>.mysql.database.azure.com`), unique across Azure. The engine names
  resources `<installation>-<stack>-<role>`
  (`internal/needs/recipe.go`, `resourceName`), which two customers with a
  `demo` installation both get. Add a short hash of the subscription.
- **MySQL 8.4 signs in with `caching_sha2_password`.** The application's
  driver and the job that creates the application user must support it.

### Backups and restore

| | |
|---|---|
| Retention | 1 to 35 days, default 7. |
| On demand | `az mysql flexible-server backup create --resource-group G --name SERVER --backup-name NAME` |
| Restore to a point in time | `az mysql flexible-server restore --resource-group G --name NEW --source-server SERVER --restore-time 2026-12-02T13:10:00Z`. Always a new server, without high availability and without the private endpoint; both must be added again. |
| After the server is deleted | Microsoft's pages disagree: one says the backups are deleted with it, the how-to says a deleted server can be recovered for up to five days, best effort, through the REST API only ([restore a dropped server](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/how-to-restore-dropped-server)). Plan as if they are gone. |

Commands from the [`az mysql flexible-server` reference](https://learn.microsoft.com/en-us/cli/azure/mysql/flexible-server)
(**Docs**).

## Redis

### Which product

Azure Managed Redis, as the design says. Azure Cache for Redis (Basic,
Standard, Premium) has refused new customers since 1 April 2026 and retires
on 30 September 2028; the Enterprise tiers have refused everyone since
1 April 2026 and retire on 31 March 2027
([what's new](https://learn.microsoft.com/en-us/azure/azure-cache-for-redis/cache-whats-new),
[retirement](https://learn.microsoft.com/en-us/azure/azure-cache-for-redis/retirement-faq),
**Docs**). A new instance runs Redis 7.4; 8.2 is a preview by sign-up
([upgrade](https://learn.microsoft.com/en-us/azure/redis/how-to-upgrade)).

### The module in the design cannot do what the recipe needs

`Azure/avm-res-cache-redisenterprise` 0.3.0 passes `validate` with the
recipe's inputs (**Run**), and still cannot build the recipe. Read from its
source:

- **It has no input for access keys.** Its database body sets
  `clientProtocol`, `evictionPolicy`, `clusteringPolicy` and `modules` and
  nothing else (`main.managed_redis_database.tf`). Azure's default is
  access keys off, Entra ID only
  ([quickstart](https://learn.microsoft.com/en-us/azure/redis/quickstart-create-managed-redis),
  **Docs**), so the cache it creates refuses a client that sends a
  password. This is the setting the design calls decisive.
- **It cannot choose `NoCluster`.** The variable's validation lists
  `NoEviction` where `NoCluster` belongs
  (`variables.redis_database.tf`), so the third clustering policy is
  refused.
- **Its private endpoint example uses the wrong DNS zone** for this product,
  `privatelink.redisenterprise.cache.azure.net`. Azure Managed Redis uses
  `privatelink.redis.azure.net`; the other zone belongs to the retired
  Enterprise tiers
  ([private endpoint DNS](https://learn.microsoft.com/en-us/azure/private-link/private-endpoint-dns),
  **Docs**). The design has the right one.

Two bodies that can build it:

| | `azapi_resource`, written by the recipe | `azurerm_managed_redis` |
|---|---|---|
| Access keys | `accessKeysAuthentication = "Enabled"` on the database | `default_database.access_keys_authentication_enabled = true` |
| Keys in state | **No**, when `response_export_values` names only the host name | **Yes.** `primary_access_key` and `secondary_access_key` are computed attributes of the resource (**Run**, from the schema of 4.81.0 and 5.15.0), and of its data source |
| Checked at `validate` | Property names and API versions, against the provider's built-in schema. It caught a misspelt property. It does not check a SKU name or a clustering policy (**Run**) | Names and types |
| Provider | `azapi` only, so no conflict with anything | 4.61 or later for a size change in place |
| TLS floor, port | `minimumTlsVersion`, `port` | Neither can be set |

The first is the one that keeps the design's rule that no recipe output or
state holds a secret. A body in that form, with the cluster, the database,
the private endpoint and its zone group, passes `validate` on `azapi`
2.14.0 (**Run**). It is a few dozen lines the recipe owns with no
maintained module behind them, which the design should say plainly for this
one need.

### Values

| Setting | Value | Notes |
|---|---|---|
| Resource types | `Microsoft.Cache/redisEnterprise@2025-07-01` and `.../databases@2025-07-01` | Both accepted by `azapi` 2.14.0 (**Run**). 2026-09-01 is the latest stable; `accessKeysAuthentication` has been in stable versions since 2025-04-01 ([change log](https://learn.microsoft.com/en-us/azure/templates/microsoft.cache/change-log/redisenterprise/databases)). The database is always named `default`. |
| `sku.name` | `Balanced_B1` (1 GB), `Balanced_B5` (6 GB), `Balanced_B10` (12 GB) | The design's names are right ([template reference](https://learn.microsoft.com/en-us/azure/templates/microsoft.cache/redisenterprise), **Docs**). About a fifth of the memory is reserved, so 12 GB holds about 9.6. |
| `highAvailability` | `Enabled` or `Disabled` | **The default is `Enabled`**, so `Disabled` must be written for the profiles without it. It can be turned on later and never off ([architecture](https://learn.microsoft.com/en-us/azure/redis/architecture)). Zones are chosen by Azure; pass none. |
| `publicNetworkAccess` | `Disabled` | Then a private endpoint, group `redisEnterprise`, and a zone group on `privatelink.redis.azure.net`. Deleting every private endpoint puts the cache back on public access. |
| `minimumTlsVersion` | `1.2` | The API accepts `1.0`, `1.1` and `1.2` only. There is no way to require 1.3 ([TLS](https://learn.microsoft.com/en-us/azure/redis/tls-configuration)). |
| `clientProtocol` | `Encrypted` | The default. |
| `clusteringPolicy` | `EnterpriseCluster`, or `NoCluster` (see below) | **The default is `OSSCluster`.** It cannot be changed after creation, except from `NoCluster` to a clustered one. |
| `accessKeysAuthentication` | `Enabled` | Changing it later drops every connection. |
| `evictionPolicy` | a deliberate choice | The API's default is `VolatileLRU`; the module's is `AllKeysLRU`. A cache used as a queue or a session store wants `NoEviction`. |

The address the application uses is `<name>.<region>.redis.azure.net`, port
10000, over TLS, never the `privatelink` name
([connect](https://learn.microsoft.com/en-us/azure/redis/how-to-redis-access-data)).
A `rediss://` URL therefore carries the port explicitly. The user name that
goes with an access key (`default`) is **unconfirmed**; Microsoft's examples
send the key alone.

### `EnterpriseCluster` is not the same as one plain Redis

With `EnterpriseCluster` an ordinary client connects to one address, but the
data is still sharded. Only `DEL`, `MSET`, `MGET`, `EXISTS`, `UNLINK` and
`TOUCH` may span slots; any other command on several keys, and a `MULTI` or
a script that touches keys in different slots, fails with `CROSSSLOT`
([clustering policies](https://learn.microsoft.com/en-us/azure/redis/choose-clustering-policy),
**Docs**). `SELECT` to a database other than 0 is refused on every policy.

`NoCluster` has none of the slot rules and is limited to 25 GB, which covers
all three of the recipe's sizes; the quickstart still labels it a preview.
Which one OpenWork needs depends on its Redis client and on any queue
library it uses, many of which rely on scripts across keys. That is a
question for the application, and the answer is permanent for the cache, so
it should be settled before the first one is created. It is **unconfirmed**
here.

### Reading the keys, backups

- `az redisenterprise database list-keys --cluster-name NAME --resource-group G`
  returns `primaryKey` and `secondaryKey`
  ([reference](https://learn.microsoft.com/en-us/cli/azure/redisenterprise/database),
  **Docs**). `az redisenterprise` is an extension, not part of the core CLI
  (2.75.0 or later), and these commands are marked preview. `az` installs an
  extension on first use only when it may ask; a run without a terminal
  needs `az extension add --name redisenterprise` first, or the keys read
  through `az rest` on the `listKeys` action.
- There is no scheduled backup. Persistence needs high availability and is
  not a backup. `az redisenterprise database export --sas-uri` writes to a
  container that must not be behind a firewall or a private link
  ([import and export](https://learn.microsoft.com/en-us/azure/redis/how-to-import-export-data)).
  The design already leaves `backupDays` out on Azure.
- A maintenance window is still a preview, in a preview API version only
  ([scheduled maintenance](https://learn.microsoft.com/en-us/azure/redis/scheduled-maintenance)).
  The design leaves it out.
- **Capacity.** A report from June 2026 has East US refusing a
  `Balanced_B1` ("Creation of Azure Managed Redis is not supported for your
  subscription in East US"), cleared after the resource provider was
  registered again. No default quota is published. **Unconfirmed** for any
  given subscription until the first create.

## State and access

### The state account

The engine has no Azure backend yet (`internal/needs/state.go` refuses every
cloud but AWS). What it needs:

- **A name Azure accepts.** A storage account's name is 3 to 24 lower-case
  letters and digits, unique across Azure. `StateBucket()` builds
  `differently-<installation>-<target>-<account>-state`, cut to 63; the
  backend refuses a name like that before it calls Azure (**Run**: "invalid
  storage account name: Azure requires a storage account name consists of
  3-24 lowercase characters and numbers only"). Use a short prefix and a
  hash of the installation, the target and the subscription, keep the
  readable names in tags, and check it with
  `az storage account check-name --name NAME`. The state goes in a container
  inside it (for example `tfstate`), one blob per stack.
- **Created through the management plane**, so that Contributor is enough
  and no data role is needed to create it:

  ```bash
  az storage account create --name NAME --resource-group GROUP --location REGION \
    --sku Standard_LRS --kind StorageV2 --min-tls-version TLS1_2 \
    --allow-shared-key-access false --allow-blob-public-access false \
    --tags managed-by=differently differently-installation=NAME
  az storage account blob-service-properties update --account-name NAME --resource-group GROUP \
    --enable-versioning true --enable-delete-retention true --delete-retention-days 30 \
    --enable-container-delete-retention true --container-delete-retention-days 30
  az storage container-rm create --storage-account NAME --resource-group GROUP --name tfstate
  ```

  Every flag is on the [`az storage account`](https://learn.microsoft.com/en-us/cli/azure/storage/account)
  and [`container-rm`](https://learn.microsoft.com/en-us/cli/azure/storage/container-rm)
  pages (**Docs**). `--sku` defaults to `Standard_RAGRS` and shared-key
  access defaults to on, so both must be written.
  `az storage container create --auth-mode login` would need the data role
  first; `container-rm` does not.
- **A data role, and a wait.** With shared keys off, reading and writing
  state needs `Storage Blob Data Contributor` on the container or the
  account. Owner and Contributor do not include it: they "permit a security
  principal to manage a storage account, but don't provide access to the
  blob data"
  ([authorize with Entra ID](https://learn.microsoft.com/en-us/azure/storage/blobs/authorize-access-azure-active-directory),
  **Docs**). The engine must assign it to whoever applies, which itself
  needs the right to assign roles, and a new assignment "can take up to 10
  minutes" to take effect
  ([troubleshooting](https://learn.microsoft.com/en-us/azure/role-based-access-control/troubleshooting)).
  A first `init` straight after creating the account fails with
  `AuthorizationPermissionMismatch`. Retry for some minutes before
  reporting it, and say what is being waited for.
- **Versioning adds up.** Each lock and unlock writes the blob's metadata,
  and every such write is a new version; Microsoft advises fewer than 1,000
  versions per blob
  ([versioning](https://learn.microsoft.com/en-us/azure/storage/blobs/versioning-overview)).
  Add a lifecycle rule that deletes versions older than, say, 90 days.

### The backend block

Unknown arguments are a hard error at `init`, and the two tools differ:
`lookup_blob_endpoint` exists only in Terraform (1.11.4 and later),
`timeout_seconds` only in OpenTofu (read from both backends' source at their
release tags, **Docs**). This block is accepted by OpenTofu 1.11 to 1.13 and
Terraform 1.11 to 1.17:

```hcl
terraform {
  backend "azurerm" {}
}
```

```hcl
# backend.hcl
storage_account_name = "NAME"
container_name       = "tfstate"
key                  = "stacks/STACK/needs.tfstate"
use_azuread_auth     = true
tenant_id            = "TENANT"
```

Both OpenTofu 1.13.11 and Terraform 1.17.3 accept these arguments, with
`use_cli` and `subscription_id` as well, and reach the sign-in step
(**Run**).
`resource_group_name` and `subscription_id` are not needed with
`use_azuread_auth`. Leave `use_cli` and `use_oidc` to the environment so one
file serves a person and a pipeline. Locking is a lease on the blob; there
is no `use_lockfile` here, and the backend refuses the argument (**Run**).

### Where the two tools differ

Every configuration on this page gave the same answer on both tools: the
rendered cluster, the cluster with its own network, MySQL on the module,
Redis on the module and on `azapi` all pass, and the cluster's provider
together with the MySQL module fails at `init` on both. Both accept a bare
SKU name at `validate`. They differ here (**Run** for each):

| | OpenTofu 1.13.11 | Terraform 1.17.3 |
|---|---|---|
| `lookup_blob_endpoint` in the backend | Refused: "not expected for the selected backend type" | Accepted |
| `timeout_seconds` in the backend | Accepted | Refused, with the same message |
| A storage account name with hyphens | Refused at `init`, before any call | **Not checked.** `init` goes on to sign in, and the name fails later at Azure |
| No `az` session | An error for every sign-in method, none naming `az login` | "Please run 'az login' to setup account" |
| The lock file | Records `registry.opentofu.org/...` | Records `registry.terraform.io/...`. Given OpenTofu's lock file, Terraform ignored its entries, chose versions afresh and rewrote the file |

Three consequences. Differently must check the state account's name itself,
because only one tool does. The generated backend file must hold only the
arguments above. And the design's "the generated folder carries a
`.terraform.lock.hcl`" needs one lock file per tool, or the versions pinned
exactly in `required_providers`: a lock file written by one tool pins
nothing for the other.

### Signing in

- **A person.** Both providers and the backend run the `az` on the path
  (`az account get-access-token`). `azurerm` needs `subscription_id`, in the
  provider block or `ARM_SUBSCRIPTION_ID`; the design's provider block has
  it. `azapi` falls back to the CLI's current subscription, which may not be
  the target's, so give it `subscription_id` too. Add `tenant_id` when the
  person belongs to several tenants.
- **Writes need a sign-in with MFA.** Since October 2025 Azure refuses
  create, update and delete calls from a user account that signed in without
  MFA; reads still work, so **a plan succeeds and the apply fails** with
  "Users must authenticate with multi-factor authentication to create or
  update resources"
  ([mandatory MFA](https://learn.microsoft.com/en-us/entra/identity/authentication/concept-mandatory-multifactor-authentication),
  **Docs**). The fix is `az logout`, then `az login --tenant TENANT`.
  Service principals and managed identities are not affected.
- **With no session**, OpenTofu's backend prints an error for every sign-in
  method it knows (client certificate, client secret, Azure DevOps, OIDC)
  and never mentions `az login`; Terraform's says to run it (**Run**). Differently should run `az account show`
  first and refuse with the one fix, as it does for AWS.
- **A pipeline.** The providers and both backends exchange GitHub's token
  themselves: `permissions: id-token: write`, and `ARM_USE_OIDC=true`,
  `ARM_USE_CLI=false`, `ARM_CLIENT_ID`, `ARM_TENANT_ID`,
  `ARM_SUBSCRIPTION_ID`. `azure/login` is needed only for the `az` commands
  Differently runs itself (the state account, `az aks get-credentials`,
  reading the Redis keys); its current major is v3, and the kit in
  `deploy/github-actions/differently.yml` uses v2, now in maintenance. An
  `az` session from `azure/login` cannot refresh in a long job (reported in
  [Azure/login#441](https://github.com/Azure/login/issues/441), not on an
  official page), which is a reason not to let Terraform use it.
- **The federated credential's subject.** For a repository created, renamed
  or transferred after 15 July 2026 GitHub sends
  `repo:ORG@ORG_ID/REPO@REPO_ID:...`, and Entra compares the subject exactly
  ([immutable subjects](https://learn.microsoft.com/en-us/entra/workload-id/workload-identities-github-immutable-subjects),
  **Docs**). A credential written as `repo:ORG/REPO:ref:refs/heads/main`
  then fails with `AADSTS700213`. The `azure/login` log prints the subject
  the workflow really sent; copy it from there.

### Roles

| To do this | The identity needs |
|---|---|
| Create the resource group, the network, the cluster, MySQL, Redis, private endpoints, DNS zones, the state account; register resource providers | **Contributor** on the subscription |
| Assign Network Contributor to the cluster's identity, and `Storage Blob Data Contributor` on the state container | A role that may assign roles: **Role Based Access Control Administrator**, User Access Administrator or Owner |
| Put the `CanNotDelete` lock on MySQL (`deletionProtection`) | **User Access Administrator** or Owner. Contributor cannot, and neither can Role Based Access Control Administrator ([built-in roles](https://learn.microsoft.com/en-us/azure/role-based-access-control/built-in-roles/privileged), [locks](https://learn.microsoft.com/en-us/azure/azure-resource-manager/management/lock-resources), **Docs**) |
| Read and write state | `Storage Blob Data Contributor` on the container |

So the smallest set for everything on this page is **Owner**, or
Contributor with User Access Administrator. With Contributor alone the
apply fails part-way, at the first role assignment or at the lock, after the
server already exists. Check the role before planning and refuse with the
fix.

### What a new subscription lacks

- **Resource providers.** Register `Microsoft.ContainerService`,
  `Microsoft.Network`, `Microsoft.Compute`, `Microsoft.Storage`,
  `Microsoft.ManagedIdentity`, `Microsoft.DBforMySQL`, `Microsoft.Cache` and,
  to raise quotas from the CLI, `Microsoft.Quota`. Which of these a new
  subscription already has is **unconfirmed**; registering one twice is
  harmless. `cloud apply` registers the first five before it creates a
  cluster; nothing registers `Microsoft.DBforMySQL`, `Microsoft.KeyVault`
  (the MySQL recipe keeps the password in a vault) or `Microsoft.Cache`
  (finding 29).
- **Quota.** vCPUs per region and per VM family (see clusters); MySQL has
  its own vCore quota per family (`standardDADSv5Family`, 4 vCores for a
  zone-redundant `D2ads_v5`).
- **Region access** for MySQL and, by one report, for Redis.
- **Policies** an organization assigned (allowed locations, storage without
  public network access) cannot be seen from outside. A policy that forces
  the state account off the public network would block a laptop from it.

## Helm and Kubernetes on AKS

What the [chart contract](https://github.com/different-ai/differently/pull/249)
and a stack's values meet on AKS.

- **Storage classes.** Built in: `managed-csi` (Standard SSD),
  `managed-csi-premium`, `azurefile-csi`, `azurefile-csi-premium` and two
  blob classes. `default` is the same as `managed-csi`, and every one
  deletes the disk with the claim
  ([storage](https://learn.microsoft.com/en-us/azure/aks/concepts-storage),
  **Docs**). A chart that names no class gets Standard SSD, which is enough
  to start a bundled MySQL and slow for one under load;
  `managed-csi-premium` works on the `s` sizes Differently uses. A disk
  holds one writer on one node (`ReadWriteOnce`): a chart whose pods share a
  volume needs `azurefile-csi`. A chart that hard-codes another cloud's
  class name (`gp3`, `standard-rwo`) leaves its claim pending for ever, with
  no error from Helm, so the class must be a chart value. The binding mode
  of the built-in classes is **unconfirmed**.
- **Ingress.** Do not build on NGINX here. Upstream ingress-nginx stopped in
  March 2026, and Microsoft patched the application routing add-on's NGINX
  only "through November 2026"
  ([application routing](https://learn.microsoft.com/en-us/azure/aks/app-routing),
  **Docs**). Microsoft now points to the Gateway API: the application
  routing add-on's Gateway implementation, Application Gateway for
  Containers, or the Istio add-on. For the chart contract this means
  `ingress.className` must be a value the stack sets, and a chart that can
  only emit an `Ingress` needs a controller the customer chooses. A cluster
  as Differently creates it has no ingress controller at all, so an
  `Ingress` gets no address and Helm still reports success.
- **Load balancers.** A `Service` of type `LoadBalancer` gets a new public
  address on the cluster's Standard load balancer. For a private one the
  annotation is `service.beta.kubernetes.io/azure-load-balancer-internal: "true"`
  ([internal load balancer](https://learn.microsoft.com/en-us/azure/aks/internal-lb)).
  An HTTP health probe goes to `/` unless
  `service.beta.kubernetes.io/azure-load-balancer-health-probe-request-path`
  says otherwise; a service that answers `/` with a redirect or 404 is
  marked unhealthy and gets no traffic. A new subscription has few public
  addresses (10 to 20), which matters only for many services.
- **How a pod reaches the database privately.** In overlay mode a pod's
  traffic leaves with its node's address, so a private endpoint in the same
  virtual network is reachable with no extra route
  ([overlay](https://learn.microsoft.com/en-us/azure/aks/concepts-network-azure-cni-overlay),
  **Docs**). The name is the other half: CoreDNS forwards to Azure's
  resolver, which answers from a private DNS zone only when that zone is
  linked to the virtual network. Without the link the public name resolves
  to a public address that refuses the connection, and the application
  reports a timeout, not a DNS error. The recipe therefore owns three things
  beyond the server: the zone (`privatelink.mysql.database.azure.com`,
  `privatelink.redis.azure.net`), its link to the cluster's network, and the
  endpoint's zone group. Two stacks on one cluster need the same zone, and a
  resource group holds one zone of a given name: the zone and its link
  belong to the target, created once, and each stack's configuration takes
  the zone's ID. Creating the zone in each stack's configuration fails on
  the second stack. That each step resolves from a pod end to end is
  inferred from three pages and **unconfirmed** by a run.
- **Network policy.** A chart's own `NetworkPolicy`, or the sandbox egress
  policy, must allow the private endpoint subnet on 3306 and 10000, and DNS
  (see 1.37 above). `ipBlock` does not select pods or nodes under Cilium.
- **TLS to the needs.** MySQL presents a certificate that chains to DigiCert
  Global Root G2 or Microsoft RSA Root CA 2017; both are in ordinary system
  trust stores, so `caCertificate` can stay empty on Azure unless the image
  has no CA bundle. Redis is TLS only on port 10000; a chart that assumes
  6379 or `redis://` cannot connect.
- **Secrets from Key Vault.** External Secrets with `authType: WorkloadIdentity`
  needs the cluster's workload identity on (item 4 under
  [clusters](#clusters)), the pod label `azure.workload.identity/use: "true"`
  and the service account's `azure.workload.identity/client-id`. A managed
  identity takes at most 20 federated credentials.

## The builders' Azure code

When this page was first written neither builder had Azure code. Both do
now, and it was read and validated on the day it merged:
[after the Azure code merged](#after-the-azure-code-merged) has the result.
In short:

- **Clusters** (`infra_render.go`, `infra_terraform.go`, `internal/tfrun`):
  the rendered cluster is right in every point this page raised. Open:
  the state container's creation (26), the principal type (30), the
  upgrade channel (31).
- **Needs** (`internal/needs`): the MySQL recipe took the sizes, the
  backup and availability settings, the lock, the unique name and the
  private endpoint. Its state path is right where the cluster's is not.
  Open: the shared DNS zone (27), the password in two places (28),
  provider registration (29). There is no Redis recipe for Azure; findings
  1 and 17 and the [Redis](#redis) section are what it has to get right.
- **Stacks, Helm and secrets**: no Azure-specific code. What it meets on
  AKS is under [Helm and Kubernetes](#helm-and-kubernetes-on-aks).

Both builders were sent these findings as they were confirmed.

Configurations that passed `validate` while writing this page, kept with the
sessions' shared notes, not in the repository: the cluster as first
rendered, a cluster with its own network, MySQL on the module, Redis on
`azapi`, and the combined one that fails.

## Before the first real run

In this order. Every command reads or registers; none creates a billed
resource. `SUB` is the subscription ID, `REGION` the target's location.

1. **Tools.** `az` 2.76 or later (`az version`), `tofu` or `terraform` 1.11.1
   or later, `helm`, `kubectl`, and the Redis extension:

   ```bash
   az extension add --name redisenterprise
   ```

2. **Sign in with MFA, to the right tenant and subscription.**

   ```bash
   az logout
   ```

   ```bash
   az login --tenant TENANT
   ```

   ```bash
   az account set --subscription SUB
   ```

   ```bash
   az account show --query "{subscription:id, tenant:tenantId, user:user.name}"
   ```

3. **Role.** Owner, or Contributor with User Access Administrator, on the
   subscription:

   ```bash
   az role assignment list --assignee "$(az ad signed-in-user show --query id -o tsv)" --scope /subscriptions/SUB --include-inherited --include-groups --query "[].roleDefinitionName" -o tsv
   ```

4. **Resource providers.** Register and wait until each says `Registered`:

   ```bash
   for ns in Microsoft.ContainerService Microsoft.Network Microsoft.Compute Microsoft.Storage Microsoft.ManagedIdentity Microsoft.DBforMySQL Microsoft.KeyVault Microsoft.Cache Microsoft.Quota; do az provider register --namespace $ns --subscription SUB --wait; done
   ```

   ```bash
   az provider list --subscription SUB --query "[?contains(['Microsoft.ContainerService','Microsoft.Network','Microsoft.Compute','Microsoft.Storage','Microsoft.ManagedIdentity','Microsoft.DBforMySQL','Microsoft.KeyVault','Microsoft.Cache'], namespace)].{namespace:namespace, state:registrationState}" -o table
   ```

5. **The node size is offered to this subscription in this region.** No row
   may say `NotAvailableForSubscription`:

   ```bash
   az vm list-skus --location REGION --size Standard_D4s_v5 --all --output table
   ```

6. **vCPU quota.** `Total Regional vCPUs` and `Standard DSv5 Family vCPUs`
   need a limit of at least 16 (8 for two nodes, the rest for upgrades):

   ```bash
   az vm list-usage --location REGION --output table
   ```

7. **MySQL may be created here.** The answer must list `8.4` and the size
   (`Standard_B2s` or `Standard_D2ads_v5`), with zones for `production`:

   ```bash
   az mysql flexible-server list-skus --location REGION --output table
   ```

8. **Names are free.** The state account, the MySQL server and the cache are
   DNS names:

   ```bash
   az storage account check-name --name STATEACCOUNT
   ```

9. **Decide before creating**, because none of these can be changed in
   place: the Redis clustering policy (`EnterpriseCluster` or `NoCluster`),
   zone-redundant availability for MySQL, the region, and the cluster's
   network ranges.

10. **For a pipeline**, an app registration or managed identity with a
    federated credential whose subject is copied from a first run's
    `azure/login` log, the roles of step 3, and `ARM_USE_OIDC=true`,
    `ARM_USE_CLI=false`, `ARM_CLIENT_ID`, `ARM_TENANT_ID`,
    `ARM_SUBSCRIPTION_ID`.

On the first `cloud apply` of a new target, a stop at the state container
or at `init` with a permission error is finding 26: wait a few minutes and
run it again. After the first apply of a stack with a database, compare the
vault's password with the server before trusting it (finding 28): connect
from a pod with the value `az keyvault secret show` returns.

After the first apply, three things to look at before trusting it: a pod
resolves the database's name to a `10.` address
(`kubectl run -it --rm dns --image=busybox --restart=Never -- nslookup NAME.mysql.database.azure.com`),
the cache accepts the key on port 10000 over TLS, and the state blob exists
with a lease released (`az storage blob list --account-name STATEACCOUNT --container-name tfstate --auth-mode login -o table`).

### Expected cost

East US, pay as you go, 730 hours a month, from Azure's retail price API on
2 December 2026; the pricing pages themselves showed no numbers. Per hour is
what a short first run costs.

| What | Per hour | Per month |
|---|---|---|
| Cluster: 2 x `Standard_D4s_v5`, Free tier, one public address | $0.39 | $284, plus OS disks and load balancer rules (not priced) |
| The same on the Standard tier | $0.49 | $357 |
| MySQL `small`: `B_Standard_B2s`, 20 GiB | $0.07 | $52 |
| MySQL `production`: `GP_Standard_D2ads_v5`, zone-redundant, 50 GiB | $0.36 | $261 |
| Redis `small`: `Balanced_B1` | $0.03 to $0.06 | $23 to $47 |
| State account, two private endpoints, two DNS zones | under $0.03 | under $20 (an estimate, not read from the price API) |

Whether the Redis meter is per node, and so doubles with high availability,
is **unconfirmed**; the table gives both. A first run of the `small`
profile left up for a working day is about $5; a `production` stack left up
for a month is about $600 to $700 with the cluster. Delete in this order to
stop the charges: the stack's needs (after `deletionProtection: false`),
then the cluster, then the state account.

## What was not checked

- **Nothing ran against Azure.** Every statement about what Azure does at
  creation comes from a page. The ones most worth watching on the first run:
  `public_network_access = "Disabled"` at creation of a MySQL server with no
  delegated subnet; the 20 GiB minimum; that a pod resolves and reaches both
  private endpoints; the user name that goes with a Redis access key; how
  long the data role takes to work on the state container.
- **Older versions of the tools.** OpenTofu 1.13.11 and Terraform 1.17.3
  were run. What 1.11 and 1.12 of either accept in the backend was read from
  source. The Azure Verified Modules are not tested on OpenTofu by their
  maintainers; here they passed `validate` on both tools, which proves the
  syntax and nothing about an apply.
- **`tofu plan`** needs a sign-in, so no plan was made. `validate` did not
  catch a wrong SKU name, a wrong version string or a wrong clustering
  policy, and neither will the recipes' tests unless they compare against a
  list.
- **Linters.** `tflint`, `trivy` and `checkov` were not installed.
- **The Azure recipes themselves**, which do not exist yet.
- **Quota numbers.** Microsoft publishes no default vCPU or MySQL vCore
  quota per kind of subscription. The 10 regional vCPUs come from
  Differently's VM install in October 2026.
- **Which resource providers a new subscription already has.**
- **Policies an organization assigns** to its subscriptions.
- **Whether OpenWork works with `EnterpriseCluster`.** It depends on the
  application's Redis commands, which were not read.
- **The 4.x and 5.x differences of `azurerm_mysql_flexible_server`** beyond
  the schema, and `azurerm` 5's behaviour for `kubernetes_version` under
  automatic upgrades.
- **Azure Managed Redis and MySQL in regions other than East US**, and the
  sovereign clouds.
- **Prices** other than the meters listed; reservations and savings plans.
