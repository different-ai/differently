# Need recipes and self-serve defaults (2026-12-02)

**A design, not a feature.** No released Differently reads `stacks`, renders
a database or shows the screen described here. This page proposes how
Differently should supply what an application needs and does not bring, such
as MySQL or Redis, so that a person can accept every default and still get
something an experienced operator would have built.

Two decisions drive it:

1. **Differently is opinionated.** For each need, on each cloud, at each
   profile, there is one reviewed recipe: the product, and every setting of
   it. The customer does not choose between Aurora and RDS.
2. **Defaults are preselected, and detail is disclosed in steps.** Accepting
   writes nothing about a need. Adjusting writes one of a few named
   overrides. Replacing swaps the recipe for the customer's own instance or
   another provider.

The application arrives as the vendor's Helm chart. Each recipe is
Terraform, on every cloud: standard files that OpenTofu or Terraform can
run, a thin layer of chosen inputs over a maintained module where one fits.

The [cloud standards review](cloud-integration-standards.md) is where the
choice of Terraform for these resources was argued; this page is the design
that follows from it. The engine it describes is `internal/needs`, in the
repository and in no release yet.

What the engine holds today. "Validated" means the installed OpenTofu and
Terraform both accept the rendered files (`fmt`, `init`, `validate`), and
the engine's tests plan and read outputs against a stand-in for the tool.
**No recipe has been applied on a real account.**

| Need | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| `mysql` 8.4 | Validated | Validated | Validated |
| `postgres` 17, 18, 16 | Validated | Validated | Validated |
| `redis` 7.2 | Validated | Validated | Validated |
| `objectStorage` | Validated | Validated | Validated, behind an S3 gateway ([why](#object-storage)) |

Legend: **Verified** = read in the provider's current documentation on
2026-12-02, with the link beside it; **Unverified** = not found, or the page
could not be read, and said so where it appears. Nothing here was created in
any cloud.

## Recipes

### What every recipe fixes

These hold for every need on every cloud. None is an override.

| | Fixed to | Why it is not offered |
| --- | --- | --- |
| Network | Private only: no public address, reachable from the stack's cluster and nowhere else. | The exception that is needed once is the one that stays. |
| How the application authenticates | A username and a generated password over TLS, delivered as a secret in the target's secret store. | The application reads a URL from a Secret and knows nothing of the cloud it is on. Cloud identity tokens (IAM, Entra) expire in minutes and need a driver or a sidecar that knows the cloud. |
| Encryption at rest | On, with the provider's key. | On AWS and with customer keys everywhere, it can only be set at creation. |
| TLS | Required by the server, and the CA handed to the application. | A server that also accepts plaintext is one mistyped URL from using it. |
| Version | The major the application asks for, at the provider's newest minor, with automatic minor upgrades in the maintenance window. | A database that is never patched is the usual outcome of making patching a choice. |
| Passwords | Never in Terraform state. The cloud generates and keeps them where it can; otherwise they are generated where state never sees them ([below](#what-terraform-needs-kept-out-of-sight)). | State is a file many tools and people can read. |
| Ownership | Every resource carries `managed-by=differently`, `differently-installation` and the stack's name. | `differently cloud inventory` finds them, and `diff` can tell "present" from "someone else's". |

Customer-managed keys, cross-region replicas, read replicas and public
addresses are out of the recipes on purpose. Someone who needs one runs
their own instance and uses `existing:`.

### What a profile means for a need

| Profile | For | Needs are supplied by | Availability | Protection |
| --- | --- | --- | --- | --- |
| `evaluation` | Trying it. Not for data anyone would miss. | The database and cache the chart bundles, in the cluster, on every target. The managed recipe is available by writing `provider: managed`. | One copy | None: deleting the stack deletes the data |
| `small` | A team | The target cloud's managed product | One zone | Backups, deletion protection |
| `production` | A company | The target cloud's managed product | A standby in a second zone, automatic failover | Longer backups, deletion protection |

### MySQL

The tables name each product's own settings as its documentation does. In
the generated Terraform they are the arguments of the module or resource
that sets them.

The application asks for MySQL 8. Every recipe supplies **8.4**, not 8.0:
8.0 reached end of life upstream in April 2026
([MySQL 8.0 release notes](https://dev.mysql.com/doc/relnotes/mysql/8.0/en/)),
and each cloud now charges, or is about to charge, for extended support on
it (below). MySQL 9.7 is also a long-term release
([MySQL releases](https://dev.mysql.com/doc/refman/8.4/en/mysql-releases.html));
a recipe supplies it only when an application asks for 9. An application
whose driver cannot use `caching_sha2_password` will not connect to 8.4,
where `mysql_native_password` is off by default
([native pluggable authentication](https://dev.mysql.com/doc/refman/8.4/en/native-pluggable-authentication.html)).
`diff` cannot detect that; it is the vendor's to state.

| | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| **Product** | Amazon RDS for MySQL 8.4, a Multi-AZ DB *instance* for production | Cloud SQL for MySQL 8.4, Enterprise edition | Azure Database for MySQL Flexible Server 8.4 |
| **Why this one** | Plain MySQL with managed backups and failover. Aurora is another engine at a higher price. A Multi-AZ DB *cluster* fails over faster but runs only on local-disk classes and has no storage autoscaling. | Enterprise allows the small custom machine types. Enterprise Plus starts at 2 vCPU and 16 GB. | The only MySQL service Azure offers for new servers. |
| **8.0 status** | Standard support ended 31 July 2026; paid Extended Support since. 8.4 is supported to 31 July 2029. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/MySQL.Concepts.VersionMgmt.html) | Paid extended support from 1 January 2027. 8.4 is the default major. [Verified](https://docs.cloud.google.com/sql/docs/mysql/db-versions) | Paid extended support from 1 February 2027. [Verified](https://learn.microsoft.com/en-us/azure/mysql/concepts-version-policy) |
| **Network** | `PubliclyAccessible: false`; a DB subnet group over the target's private subnets, which must span two zones ([Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_VPC.WorkingWithRDSInstanceinaVPC.html)); a security group that admits 3306 from the cluster's node security group only (design; the rule was not checked on a page). | No public IP; a Private Service Connect endpoint in the cluster's VPC. Google recommends it over private services access ([Verified](https://docs.cloud.google.com/sql/docs/mysql/private-ip)). Google's module turns it on and returns the attachment; the endpoint's address and forwarding rule are the recipe's own. | Public network access disabled; a private endpoint (group `mysqlServer`) in the cluster's virtual network and the `privatelink.mysql.database.azure.com` zone ([Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-networking)). Not VNet integration: it needs a delegated subnet, and a server cannot move from public access to it. |
| **Identity** | The master password is generated and kept by RDS in Secrets Manager, rotated every seven days ([Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/rds-secrets-manager.html)). The application never uses it: a one-time job in the cluster creates an application user (design, below). | Built-in authentication: an application user with a generated password ([Verified](https://docs.cloud.google.com/sql/docs/mysql/built-in-authentication)). The Auth Proxy is optional and not used ([Verified](https://docs.cloud.google.com/sql/docs/mysql/connect-kubernetes-engine)). | MySQL authentication, the default; Entra is left off ([Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-azure-ad-authentication)). |
| **Not used** | IAM database authentication: 15-minute tokens ([Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/UsingWithRDS.IAMDBAuth.html)) | IAM database authentication: one-hour tokens ([Verified](https://docs.cloud.google.com/sql/docs/mysql/iam-authentication)) | Entra authentication: needs a managed identity on the server |
| **TLS** | A parameter group with `require_secure_transport=1`; it is off by default on 8.4. TLS 1.2 and 1.3 only. The CA is AWS's global bundle. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/mysql-ssl-connections.require-ssl.html), [bundle](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/UsingWithRDS.SSL.html) | `ssl_mode = ENCRYPTED_ONLY`; the default allows plaintext. The per-instance CA, read from the instance. [Verified](https://docs.cloud.google.com/sql/docs/mysql/configure-ssl-instance) | `require_secure_transport` is on by default; `tls_version` set to 1.2 and 1.3. Clients trust DigiCert Global Root G2 and Microsoft RSA Root CA 2017. [Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/security-tls) |
| **Encryption at rest** | `StorageEncrypted: true` with the AWS managed key. Off by default, creation only, cannot be turned off. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/Overview.Encryption.html) | Google's key; a customer key is creation only. [Verified](https://docs.cloud.google.com/sql/docs/mysql/configure-cmek) (the default is implied, not stated) | AES-256, always on. [Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/security-customer-managed-key) |
| **Availability** (`production`) | `MultiAZ: true`: one standby in another zone, failover in one to two minutes. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/Concepts.MultiAZ.html) | `availability_type = REGIONAL`: a standby in a second zone, failover in about a minute; needs backups and binary logging. [Verified](https://docs.cloud.google.com/sql/docs/mysql/high-availability) | Zone-redundant high availability, failover in 60 to 120 seconds. **Creation only**, and not on Burstable sizes. [Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-high-availability) |
| **Backups** | Automated backups kept `backupDays` (0 to 35). Point-in-time restore to within about five minutes, always into a new instance. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_PIT.html) | `backupDays` daily backups (1 to 365, default 7) and binary logs for point-in-time restore, always into a new instance. [Verified](https://docs.cloud.google.com/sql/docs/mysql/backup-recovery/backing-up). The log retention limit for MySQL is **unverified** (7 days assumed). | Kept `backupDays` (1 to 35, default 7); restore always creates a new server. [Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-backup-restore) |
| **On delete** | Deletion protection, and a final snapshot when the instance is destroyed (`skip_final_snapshot = false`, an input of the [module](https://github.com/terraform-aws-modules/terraform-aws-rds)). | `deletion_protection_enabled`, and a final backup on delete kept 30 days. [Verified](https://docs.cloud.google.com/sql/docs/mysql/deletion-protection) | No deletion-protection flag exists: a `CanNotDelete` management lock. Deleting the server deletes its backups; one page says a deleted server is restorable for five days, another says not. **Conflicting**, treated as gone. |
| **Maintenance** | `AutoMinorVersionUpgrade: true`; `maintenanceWindow` as `ddd:hh24:mi-ddd:hh24:mi`. Verified from a summary of the page, not its text. | A one-hour window on a day and hour; update track `stable` (Google's "week 2"). [Verified](https://docs.cloud.google.com/sql/docs/mysql/maintenance) | A custom window (day and hour). Not on Burstable sizes, where it is system-managed. [Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-maintenance) |
| **Storage** | gp3, from 20 GiB, grows by itself up to twice `storageGiB` (`MaxAllocatedStorage`). Never shrinks. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/CHAP_Storage.html) | SSD, from 10 GB, automatic increase on. Google's pages disagree on shrinking; treated as never. [Verified](https://docs.cloud.google.com/sql/docs/mysql/instance-settings) | From 20 GiB, autogrow on. Never shrinks. [Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-service-tiers-storage) |

Sizes, by vCPU and memory:

| `size` | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| `small` | `db.t4g.medium` (2, 4 GiB) | `db-custom-1-3840` (1, 3.75 GB) | `Standard_B2s` (2, 4 GiB), Burstable |
| `medium` | `db.m7g.large` (2, 8 GiB) | `db-custom-2-7680` (2, 7.5 GB) | `Standard_D2ads_v5` (2, 8 GiB) |
| `large` | `db.m7g.xlarge` (4, 16 GiB) | `db-custom-4-15360` (4, 15 GB) | `Standard_D4ads_v5` (4, 16 GiB) |

Sources: [RDS instance classes](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/Concepts.DBInstanceClass.Summary.html)
(m7g verified with MySQL 8.4; the t4g figures come from a summary of the
page), [Cloud SQL machine types](https://docs.cloud.google.com/sql/docs/mysql/machine-series-overview),
[Azure service tiers](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-service-tiers-storage).
`small` is a burstable or shared class on AWS and Azure. On Azure it cannot
have high availability or a custom maintenance window, so `size: small` with
`highAvailability: true` is refused there with the fix ("use `medium`").

Per profile, and the overrides:

| Override | Type and limits | `evaluation` (if managed) | `small` | `production` | Changing it later |
| --- | --- | --- | --- | --- | --- |
| `size` | `small`, `medium`, `large` | `small` | `small` | `medium` | Restarts the database |
| `storageGiB` | integer, 20 to 1000, only upward | 20 | 20 | 50 | Online |
| `backupDays` | integer, 1 to 35 | 1 | 7 | 14 | Online |
| `highAvailability` | boolean | off | off | on | Online on AWS and Google Cloud. **Replaces the server on Azure.** |
| `deletionProtection` | boolean | off | on | on | Online |
| `maintenanceWindow` | a day and an hour, UTC | Sunday 03:00 | Sunday 03:00 | Sunday 03:00 | Online |

**The application user (design, not verified by a run).** Each cloud creates
an administrator, whose password the cloud keeps (AWS) or that is passed as
a write-only argument and so never stored in state (Google Cloud, Azure). The recipe then runs one job in the cluster, as that
administrator, that creates the database and one user limited to it with a
generated password, and stores the URL in the target's secret store. The
application gets that user. This keeps RDS's seven-day rotation of the
master password away from the application, and makes `outputs` the same on
every cloud, and the application's password is generated in the cluster,
where Terraform never sees it. It is the largest piece of the recipe that is
Differently's own code and not a module's.

### PostgreSQL

Added after the design, in the shape of the MySQL recipes: the same
profiles, the same overrides and the same outputs, on the same module
family per cloud. The engine supplies PostgreSQL **17** when a release names
no version, and **18** or **16** when it asks. 17 is the newest major for
which every size below is documented on all three clouds; 14 leaves
standard support on each cloud in early 2027 and is not offered. Read on
2026-12-02; nothing here was created in any cloud.

| | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| **Product** | Amazon RDS for PostgreSQL, a Multi-AZ DB instance in `production` | Cloud SQL for PostgreSQL, Enterprise edition | Azure Database for PostgreSQL Flexible Server |
| **Versions** | 18, 17, 16 and 15 are in standard support. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/PostgreSQLReleaseNotes/postgresql-release-calendar.html). The recipe passes the major alone, so RDS chooses the minor. That the three sizes are sold for 18 is **unverified**: the instance class page stops at 17. | 18 is the default; 13 and older are in paid extended support. [Verified](https://docs.cloud.google.com/sql/docs/postgres/db-versions) | 18, 17, 16, 15 and 14 are generally available; 14 retires on 31 January 2027. [Verified](https://learn.microsoft.com/en-us/azure/postgresql/configure-maintain/concepts-supported-versions) |
| **Body** | `terraform-aws-modules/rds` 7.2.2, as for MySQL: `engine = "postgres"` and `family = "postgres17"`. The module makes no option group for PostgreSQL. | `sql-db//modules/postgresql` 28.4.0, which needs the provider at 7.26 or later. The user is the recipe's own resource, because the module's keeps its password in state. | `avm-res-dbforpostgresql-flexibleserver` 0.3.0, which takes the write-only password. It shares a configuration with the MySQL module (azurerm 4.x). |
| **Edition or tier** | `db.t4g.medium`, `db.m7g.large`, `db.m7g.xlarge` | From PostgreSQL 16 on, Cloud SQL chooses Enterprise Plus unless told otherwise ([Verified](https://docs.cloud.google.com/sql/docs/postgres/editions-intro)); the recipe always sets Enterprise, which allows `db-custom-1-3840`. | `B_Standard_B2s`, `GP_Standard_D2ds_v5`, `GP_Standard_D4ds_v5`. No standby on the burstable size. [Verified](https://learn.microsoft.com/en-us/azure/postgresql/compute-storage/concepts-compute) |
| **TLS** | `rds.force_ssl = 1`, the default since 15 and set anyway. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/PostgreSQL.Concepts.General.SSL.html). `verify-full` with the RDS bundle. | `ssl_mode = "ENCRYPTED_ONLY"`. `required`: the host is the endpoint's address, so the name is not checked. | `require_secure_transport` is on by default. `verify-full`; Microsoft says name checking may fail through a private endpoint depending on DNS ([Verified](https://learn.microsoft.com/en-us/azure/postgresql/security/security-tls)), so this is **unverified** until a first run. |
| **Storage** | gp3 from 20 GiB, growing by itself to twice `storageGiB` | SSD from 20 GiB, growing by itself | Fixed sizes that double: 32, 64, 128 GiB and up; any other `storageGiB` is refused. **Auto-grow is off**: it doubles the disk, the provider replaces a server whose configured disk is smaller than its real one, and whether it ignores a size auto-grow raised is **unverified**. [Verified](https://learn.microsoft.com/en-us/azure/postgresql/compute-storage/concepts-storage-premium-ssd) |
| **Backups** | 1 to 35 days | Daily backups, with write-ahead logs for restoring to a moment, up to seven days on Enterprise | 7 to 35 days; fewer than 7 is refused. [Verified](https://learn.microsoft.com/en-us/azure/postgresql/backup-restore/concepts-backup-restore) |
| **Snapshot before an update** | `aws rds create-db-snapshot` | `gcloud sql backups create` | `az postgres flexible-server backup create`, which Azure refuses on a burstable server ([Verified](https://learn.microsoft.com/en-us/azure/postgresql/configure-maintain/concepts-limits)). On the small size the engine says there is no snapshot and takes none. |
| **Password** | Generated and kept by RDS in Secrets Manager | Ephemeral, written to the user and to Secret Manager through write-only arguments | Ephemeral, written to the server and to a Key Vault through write-only arguments |

**Unverified** on Google Cloud: that the recipe's user, a member of
`cloudsqlsuperuser`, may create tables in the `public` schema of the
database the API creates. The documentation says so only for databases made
in the console.

Like every recipe, these name their resources
`<installation>-<target>-<stack>-<need>`, within each cloud's own limit.

### Redis

The application asks for Redis and speaks to one address with a password.
That rules out anything that needs a cluster-aware client. On two clouds
the recipe supplies Valkey, the Linux Foundation fork of Redis 7.2.4, which
existing Redis clients use unchanged ([Valkey migration](https://valkey.io/topics/migration/)).
A recipe declares `compatibleWith: redis 7.2`; an application that needs a
Redis 7.4 or 8 feature must say so, and gets a refusal on AWS and Google
Cloud that names `existing:`.

| | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| **Product** | Amazon ElastiCache for Valkey: a node-based replication group, cluster mode disabled | Memorystore for Valkey, cluster mode disabled | Azure Managed Redis (Redis 7.4), Balanced tier |
| **Why this one** | Valkey is 20% cheaper than Redis OSS on nodes and has the newer versions and node types; Redis OSS stops at 7.1. [Verified](https://aws.amazon.com/elasticache/pricing/), [versions](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/engine-versions.html). Not serverless: whether an ordinary non-cluster client works with it is **unverified**. | The newer product, with Valkey up to 9.1 and a single endpoint on 6379. Memorystore for Redis stops at 7.2 and puts TLS on another port. [Verified](https://docs.cloud.google.com/memorystore/docs/valkey/product-overview). That Google recommends it for new work is **unverified**. | Azure Cache for Redis retires on 30 September 2028 (Enterprise on 31 March 2027); Azure Managed Redis replaces it. [Verified](https://learn.microsoft.com/en-us/azure/azure-cache-for-redis/retirement-faq) |
| **Network** | VPC only, port 6379; a subnet group over the private subnets and a security group that admits the cluster's nodes. [Verified](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/accessing-elasticache.html) | Private Service Connect only, through a service connection policy on the cluster's network. [Verified](https://docs.cloud.google.com/memorystore/docs/valkey/networking) | `publicNetworkAccess: Disabled`; a private endpoint (group `redisEnterprise`) and the `privatelink.redis.azure.net` zone. Port 10000. [Verified](https://learn.microsoft.com/en-us/azure/redis/private-link) |
| **One address** | Cluster mode disabled: one primary endpoint. [Verified](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/Endpoints.html) | `CLUSTER_DISABLED`: one primary endpoint. [Verified](https://docs.cloud.google.com/memorystore/docs/valkey/connect-instance) | `clusteringPolicy: EnterpriseCluster`. The default, `OSSCluster`, needs a cluster-aware client. **Cannot be changed later.** [Verified](https://learn.microsoft.com/en-us/azure/redis/architecture) |
| **Identity** | One user with a generated password, in a user group (role-based access control). The older AUTH token is superseded. [Verified](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/Clusters.RBAC.html) | `TOKEN_AUTH`. Google generates the token; the recipe cannot choose it, and the mode cannot be changed. [Verified](https://docs.cloud.google.com/memorystore/docs/valkey/manage-basic-auth). **Not yet buildable:** the Terraform resource that reads the token is merged but in no released provider (see [the body of a recipe](#the-body-of-a-recipe)). | `accessKeysAuthentication: Enabled`. Entra-only is the default and an unmodified client cannot use it. [Verified](https://learn.microsoft.com/en-us/azure/redis/entra-for-authentication) |
| **TLS** | `TransitEncryptionEnabled` with mode `required`. [Verified](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/in-transit-encryption.html) | `SERVER_AUTHENTICATION`, creation only; the CA is handed over. [Verified](https://docs.cloud.google.com/memorystore/docs/valkey/about-in-transit-encryption) | `clientProtocol: Encrypted`, the default; TLS 1.2 and 1.3. [Verified](https://learn.microsoft.com/en-us/azure/redis/tls-configuration) |
| **Encryption at rest** | `AtRestEncryptionEnabled`; creation only. [Verified](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/at-rest-encryption.html) | On by default. [Verified](https://docs.cloud.google.com/memorystore/docs/valkey/about-cmek) | Microsoft's key by default. [Verified](https://learn.microsoft.com/en-us/azure/redis/how-to-encryption) |
| **Availability** (`production`) | One replica in another zone, `MultiAZEnabled` and `AutomaticFailoverEnabled`. [Verified](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/AutoFailover.html) | `replica_count` of one. Which zone the replica lands in is **unverified**. | `highAvailability: Enabled`, spread over zones automatically. Can be turned on later, **never off**. Without it there is no SLA. [Verified](https://learn.microsoft.com/en-us/azure/reliability/reliability-managed-redis) |
| **Backups** | `SnapshotRetentionLimit` = `backupDays` (0 to 35; the default is 0, no backups). [Verified](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/backups-automatic.html) | On-demand backups exist ([Verified](https://docs.cloud.google.com/memorystore/docs/valkey/manage-backups)). A backup schedule and its retention are **unverified**, so `backupDays` is not an override here yet. | No scheduled backup exists. Persistence (a snapshot every hour) needs high availability and is not a backup; export to blob storage is manual. `backupDays` is not an override here. [Verified](https://learn.microsoft.com/en-us/azure/redis/how-to-persistence) |
| **Maintenance** | A weekly window of at least an hour; minor versions through `AutoMinorVersionUpgrade`. [Verified](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/maintenance-window.html) | A weekly window, as an input of Google's module. Read in the module, not in the product's pages. | A weekly schedule exists in preview. Not set by the recipe until it is generally available. [Verified](https://learn.microsoft.com/en-us/azure/redis/scheduled-maintenance) |

Sizes, by memory:

| `size` | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| `small` | `cache.t4g.small` (1.37 GiB) | `custom-pico` (1.25 GB) | `Balanced_B1` (1 GB) |
| `medium` | `cache.m7g.large` (6.38 GiB) | `standard-small` (6.5 GB) | `Balanced_B5` (6 GB) |
| `large` | `cache.r7g.large` (13.07 GiB) | `highmem-medium` (13 GB) | `Balanced_B10` (12 GB) |

Sources: [ElastiCache node types](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/CacheNodes.SupportedTypes.html),
[Memorystore for Valkey node types](https://docs.cloud.google.com/memorystore/docs/valkey/instance-node-specification),
[Azure Managed Redis](https://learn.microsoft.com/en-us/azure/redis/overview).
The Azure names are matched to sizes by inference: the page gives the size
table as an image.

| Override | Type and limits | `evaluation` (if managed) | `small` | `production` | Changing it later |
| --- | --- | --- | --- | --- | --- |
| `size` | `small`, `medium`, `large` | `small` | `small` | `small` | Restarts or fails over |
| `highAvailability` | boolean | off | off | on | Online. On Azure it cannot go back to off. |
| `backupDays` | integer, 0 to 35. AWS only so far. | 0 | 1 | 7 | Online |
| `maintenanceWindow` | a day and an hour, UTC | Sunday 03:00 | Sunday 03:00 | Sunday 03:00 | Online |

The Redis recipes differ more between clouds than the MySQL ones. That is
the reason to own them: three settings that are not the provider's default
(no clustering and access keys on Azure, cluster mode disabled
everywhere) decide whether an unmodified application can connect at all.

**As built on Google Cloud and Azure**, where the engine's recipes depart
from the tables above (read again on 2026-12-02):

- **Google Cloud: Memorystore for Valkey 8.0 with `TOKEN_AUTH`**, as the
  provider's own resources and no module. Token authentication became
  generally available on 18 September 2026
  ([release notes](https://docs.cloud.google.com/memorystore/docs/valkey/release-notes));
  on provider 7 it is in the `google-beta` provider only, so the instance
  uses that one. The recipe never declares the resource that reads the
  token, so the token is in no state. It is read with
  `gcloud memorystore instances token-auth-users auth-tokens describe version-1`
  when the Secret is written; `gcloud` 567 has that command in its alpha
  track only, so the alpha form is tried second. The token's name and the
  field it is printed in are **unverified** until a first run. Google
  publishes no sentence recommending Valkey over Memorystore for Redis;
  the choice rests on where features land, on Memorystore for Redis
  stopping at 7.2 and on its AUTH string being an attribute Terraform keeps
  in state. TLS uses the instance's own certificate authority and the host
  is an address, so the connection is `required`, not `verify-full`.
  `backupDays` is an override (a daily backup, kept that many days) and so
  is `maintenanceWindow`. A network holds one service connection policy
  per service class: the recipe creates it unless the target says it has
  one, so a second stack on the same network needs the target to say so.
- **Azure: Azure Managed Redis with `clusteringPolicy: NoCluster`**, not
  `EnterpriseCluster`. Both give one endpoint; `EnterpriseCluster` still
  shards and refuses most commands over several keys across shards, while
  `NoCluster` behaves as a single server, up to 25 GB
  ([architecture](https://learn.microsoft.com/en-us/azure/redis/architecture)).
  Written with the `azapi` provider and not `azurerm_managed_redis`, which
  exports both access keys into state; the Azure Verified Module cannot
  turn access keys on. The key is read with
  `az redisenterprise database list-keys`, a preview command, when the
  Secret is written. No `backupDays` and no `maintenanceWindow`: Azure has
  no scheduled backup, and a window of one's own is in preview. That the
  certificate chains to a public root is **unverified**.

### Object storage

The application asks for a bucket ([the contract](../stacks/chart-contract.md#a-bucket))
and reaches it over the S3 protocol on every cloud, with an endpoint, a
region, a bucket and one key. Unlike a database, a bucket is reached at the
cloud's public endpoint, not from the cluster's network: that is what S3
clients expect, and the key reaches the stack's buckets only. Each stack
also has one identity on its cloud, the stack identity, which each of its
buckets is granted to; when the chart names the service account its pods
run as, the stack identity is federated to it, so the application may use
the cloud's own SDK as well. Read on 2026-12-07; "Verified" below means
read on that day.

**The stack identity, on Google Cloud.** The stack has one Google service
account, granted Storage Object User and Storage Legacy Bucket Reader on
each of its buckets. It holds the stack's HMAC key, and when the chart
names a service account, the application's Kubernetes service account may
act as it: `roles/iam.workloadIdentityUser` for
`serviceAccount:PROJECT_ID.svc.id.goog[NAMESPACE/KSA_NAME]`, and the
annotation `iam.gke.io/gcp-service-account` on the Kubernetes service
account; Google requires both
([Verified](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/workload-identity)).
The cluster needs the workload pool `PROJECT_ID.svc.id.goog` and node pools
on the GKE metadata server (`--workload-metadata=GKE_METADATA`), which
`differently cloud apply` turns on. Google now recommends granting the
Kubernetes service account directly, as an IAM principal
(`principal://iam.googleapis.com/projects/PROJECT_NUMBER/locations/global/workloadIdentityPools/PROJECT_ID.svc.id.goog/subject/ns/NAMESPACE/sa/KSA_NAME`),
and links to a Google service account only where a product's limits
require it. Here they do: an HMAC key belongs to a service account, which
such a principal is not, and such a workload "cannot generate signed URLs"
in Cloud Storage
([Verified](https://docs.cloud.google.com/iam/docs/federated-identity-supported-services)).
The updater's identity on Google Cloud uses the same link.

**The stack identity, on AWS and Azure.** On AWS it is an IAM role with the
same policy on each bucket as the IAM user whose key the application is
handed, taken through EKS Pod Identity by the application's service account
in one cluster. It is made only when the chart names a service account,
because the key is the user's. On Azure it is a user-assigned managed
identity, which the bucket's S3 gateway takes through Microsoft Entra
Workload ID on a cluster. The updater's identity already uses both
patterns.

The bucket itself, and its key:

| | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| **Product** | Amazon S3 | Cloud Storage, through its XML API, which answers S3 requests signed with an HMAC key at `https://storage.googleapis.com`. [Verified](https://docs.cloud.google.com/storage/docs/aws-simple-migration) | None. Blob Storage accepts its own REST API (and the SDKs and CLI over it), SFTP and NFS 3.0, authorized with Entra ID, a shared key or a SAS; the feature tables have no S3 row. [Verified](https://learn.microsoft.com/en-us/azure/storage/blobs/storage-blobs-introduction), [features](https://learn.microsoft.com/en-us/azure/storage/blobs/storage-feature-support-in-storage-accounts), [authorization](https://learn.microsoft.com/en-us/azure/storage/common/storage-introduction) |
| **Identity** | An IAM user whose only policy is the bucket, and the stack's IAM role with the same policy | The stack identity, a service account with Storage Object User and Storage Legacy Bucket Reader on the bucket. Object User has no `storage.buckets.get`, which `HEAD` on a bucket and its metadata (the location) need; Legacy Bucket Reader adds it and nothing that writes. [Verified](https://docs.cloud.google.com/storage/docs/access-control/iam-roles), [XML API permissions](https://docs.cloud.google.com/storage/docs/access-control/iam-xml) | — |
| **Key** | An access key, made at apply with `aws iam create-access-key` | One HMAC key of the stack identity for all the stack's buckets, made at apply with `gcloud storage hmac create`. The secret is shown once; ten keys per service account; a key must be deactivated before it is deleted; a new key takes up to 60 seconds to work. [Verified](https://docs.cloud.google.com/storage/docs/authentication/hmackeys), [gcloud](https://docs.cloud.google.com/sdk/gcloud/reference/storage/hmac/delete) | — |
| **Region signed with** | The bucket's | The bucket's location. Cloud Storage accepts any value and recommends the bucket's; Google's SDK samples use `auto`. [Verified](https://docs.cloud.google.com/storage/docs/authentication/signatures) | — |
| **Public access** | All four blocks on, ACLs disabled | Public access prevention enforced, uniform bucket-level access. [Verified](https://docs.cloud.google.com/storage/docs/public-access-prevention) | — |
| **TLS only** | A bucket policy denies `aws:SecureTransport = false` | The XML API answers HTTP and HTTPS. Only the organization policy `constraints/storage.secureHttpTransport` refuses HTTP, for a whole project or organization; no bucket setting or IAM condition does. Not set by the recipe. [Verified](https://docs.cloud.google.com/storage/docs/request-endpoints), [constraint](https://docs.cloud.google.com/storage/docs/org-policy-constraints) | — |
| **`backupDays`** | Versioning, old versions expired after that many days (0 to 365) | Soft delete for that many days: 0 (off) or 7 to 90. With versioning off an overwritten object is soft-deleted too, and Google recommends soft delete over versioning for recovery. A deleted bucket is kept for the same time. [Verified](https://docs.cloud.google.com/storage/docs/soft-delete), [versioning](https://docs.cloud.google.com/storage/docs/object-versioning), [buckets](https://docs.cloud.google.com/storage/docs/use-soft-deleted-buckets) | — |
| **`deletionProtection`** | `force_destroy` off: S3 refuses to delete a bucket that holds objects | The same: the API needs an empty bucket. Bucket Lock is not a switch: a locked policy can never be removed. [Verified](https://docs.cloud.google.com/storage/docs/deleting-buckets), [Bucket Lock](https://docs.cloud.google.com/storage/docs/bucket-lock) | — |
| **Unfinished uploads** | Removed after 7 days | Removed after 7 days (`AbortIncompleteMultipartUpload`, condition `age`); the XML API's multipart uploads are compatible with S3's. [Verified](https://docs.cloud.google.com/storage/docs/lifecycle), [multipart](https://docs.cloud.google.com/storage/docs/multipart-uploads) | — |
| **Name** | Installation, target, stack, need and account; 63 characters | Installation, target, stack, need and project; 63 characters. A name may not contain `google`, which a project ID never does. [Verified](https://docs.cloud.google.com/storage/docs/bucket-naming) | — |

**Azure: a gateway.** Microsoft's guide for AWS users maps
S3 to Blob Storage by purpose, not by protocol, and its pages on S3
workloads move the data (Storage Mover, AzCopy, Data Factory) to be used
through Azure's own API
([Verified](https://learn.microsoft.com/en-us/azure/architecture/aws-professional/storage),
[migrating from AWS](https://learn.microsoft.com/en-us/azure/migration/migrate-storage-from-aws),
[Storage Mover](https://learn.microsoft.com/en-us/azure/storage-mover/service-overview)).
No page read documents an S3 endpoint or a first-party S3 gateway,
generally available or in preview. So the managed bucket on Azure, decided
on 2026-12-02, is a storage account and a container with Versity Gateway in
front, which Differently runs beside the stack, reaching the account as
the stack identity with Storage Blob Data Contributor on the container and
never with an account key. It is built: the account has Shared Key
authorization off and public network access off, a private endpoint in the
target's network, versioning and soft delete for `backupDays`, and a
`CanNotDelete` lock with `deletionProtection`
([Verified](https://learn.microsoft.com/en-us/azure/storage/common/shared-key-authorization-prevent),
[private endpoints](https://learn.microsoft.com/en-us/azure/storage/common/storage-private-endpoints),
[soft delete](https://learn.microsoft.com/en-us/azure/storage/blobs/soft-delete-blob-overview));
the gateway is checked against Azurite, not against a real account
([a bucket](../stacks/deploy.md#a-bucket)). The Azure updates page and the
Azure Storage blog could not be searched from here, so an announcement of
an S3 endpoint there is **unchecked**.

**As built.** The Google Cloud recipe is the bucket,
`google_storage_bucket_iam_member` for the stack identity, the stack
identity itself (`google_service_account`) and, when the chart names a
service account, `google_service_account_iam_member` (Workload Identity
User for that Kubernetes service account). The AWS recipe adds
`aws_iam_role`, `aws_iam_role_policy` and `aws_eks_pod_identity_association`
when a service account takes the stack identity. The updater in the
cluster checks the HMAC key in the Secret by signing a `HEAD` on the bucket
with it (Signature Version 4, signed with the AWS SDK's signer), which
takes no IAM permission: 401 or 403 is a refused key, anything else it
cannot read stops it. Both recipes keep the key out of Terraform: neither
`aws_iam_access_key` nor `google_storage_hmac_key` is declared, because both
keep the secret in state. The Google Cloud recipe is the provider's own
resources (`google_storage_bucket`, `google_service_account`,
`google_storage_bucket_iam_member`), written against the provider's pages
([bucket](https://github.com/hashicorp/terraform-provider-google/blob/main/website/docs/r/storage_bucket.html.markdown),
[service account](https://github.com/hashicorp/terraform-provider-google/blob/main/website/docs/r/google_service_account.html.markdown))
and validated with OpenTofu 1.13 and Terraform 1.17. **Unverified** until a
first run: the JSON `gcloud storage hmac create --format=json` prints (read
as the API's resource, `secret` beside `metadata.accessId`, or both at the
top), whether `hmac list` without `--all` shows inactive keys, and the text
of the refusal when an organization restricts HMAC keys.

### In the cluster

`provider: container` means the database or cache the vendor's chart
bundles, switched on. It is the default for `evaluation`. Differently does
not choose its image or settings; the chart does, and the
[chart contract](#where-a-recipe-meets-the-chart) says what a bundled
dependency must do. What Differently holds it to:

| | Bundled MySQL | Bundled Redis |
| --- | --- | --- |
| **Profiles** | `evaluation` only. `small` and `production` refuse it, because it has no backups. | Every profile: a cache can be rebuilt. |
| **Version** | The major the release declares. A chart that pins `mysql:lts` now gets 9.7, not 8.4; pin `mysql:8.4` by digest. [Verified](https://github.com/docker-library/docs/blob/master/mysql/README.md) | Redis 7.2 or Valkey, so that a release tested on the bundled cache also works on the managed ones. Redis 7.4 and later are under RSALv2, SSPLv1 or AGPLv3 ([Redis licenses](https://redis.io/legal/licenses/)); `valkey/valkey` is BSD-licensed and is the Valkey project's image, not a Docker Official Image ([Verified](https://hub.docker.com/r/valkey/valkey)). |
| **Storage** | A StatefulSet with a volume claim. Deleting the StatefulSet keeps the claim by default. [Verified](https://kubernetes.io/docs/concepts/workloads/controllers/statefulset/) | The same |
| **Outputs** | The same Secret as a managed recipe, with `tls` set to what the bundled server offers. MySQL's self-generated certificate encrypts but cannot prove the server's identity ([Verified](https://dev.mysql.com/doc/refman/8.4/en/creating-ssl-rsa-files-using-mysql.html)), so `required`, not `verify-full`. | The same; `tls: off` if it runs plaintext inside the cluster. |
| **Overrides** | None of Differently's. The chart's own values apply. | None |

### Fixed, or a named override

| | MySQL | Redis |
| --- | --- | --- |
| Overrides | `size`, `storageGiB`, `backupDays`, `highAvailability`, `deletionProtection`, `maintenanceWindow` | `size`, `highAvailability`, `backupDays` (where the provider has backups), `maintenanceWindow` |
| Fixed | Product, edition, engine version, network, authentication, TLS, encryption, storage type and autogrow, minor upgrades, what happens on delete, ownership labels | Product, engine, single address, network, authentication, TLS, encryption, ownership labels |

An override exists when a reasonable customer's answer differs from the
profile's and the answer is a number, a switch or one of three names. A
setting whose wrong value loses data or exposes it is fixed.

## The shape of a recipe

A recipe is data, compiled into the CLI, beside the Terraform it generates. Everything a person sees about a need comes from the fields
below, so the CLI and the local console render any recipe with no code that
knows what MySQL is.

```yaml
# recipes/mysql/aws.yaml (compiled in; not something a customer writes)
need: mysql                       # the kind of need this fills
versions: ["8.4"]                 # majors it can supply; a request for another is refused
cloud: aws                        # the target cloud
product: Amazon RDS for MySQL     # the provider's own name for it
summary: "{product} {version}, {size.class}, {storageGiB} GiB, {availability}, backups kept {backupDays} days"
reason: >-
  Plain MySQL with the provider's backups, patching and failover. Aurora is
  a different engine and costs more at this size.

profiles:                         # every override has a value in every profile
  evaluation: {size: small,  storageGiB: 20, backupDays: 1,  highAvailability: false, deletionProtection: false}
  small:      {size: small,  storageGiB: 20, backupDays: 7,  highAvailability: false, deletionProtection: true}
  production: {size: medium, storageGiB: 50, backupDays: 14, highAvailability: true,  deletionProtection: true}

overrides:                        # the only things a customer can change
  size:
    type: enum
    values: {small: db.t4g.medium, medium: db.m7g.large, large: db.m7g.xlarge}
    help: Memory and CPU of the database server.
    change: restart               # online | restart | replace: what changing it later does
  storageGiB:
    type: integer
    min: 20
    max: 1000
    only: increase                # a smaller value later is refused
    change: online
  backupDays:           {type: integer, min: 1, max: 35, change: online}
  highAvailability:     {type: boolean, change: online, costs: "about twice the server price"}
  deletionProtection:   {type: boolean, change: online}
  maintenanceWindow:    {type: window, default: "sun 03:00", change: online}

fixed:                            # shown under "Everything else", never editable
  - {setting: Network,    value: "private subnets only; port 3306 from the cluster's nodes", why: "A database with a public address is the commonest way to lose one."}
  - {setting: Encryption, value: "at rest with the provider's key; TLS required", why: "Neither can be added later without replacing the server."}

module:                           # the maintained body, pinned; raising the pin is a recipe change
  source: terraform-aws-modules/rds/aws
  version: 7.2.2
inputs:                           # the module's inputs, as templates over the resolved values
  engine_version: "{version}"
  instance_class: "{size.class}"
  multi_az: "{highAvailability}"
  manage_master_user_password: true

creates:                          # what `diff` and the console list, with Terraform's type names
  - {type: aws_db_instance,       name: "{installation}-{stack}-mysql", billed: hourly}
  - {type: aws_db_subnet_group,   name: "{installation}-{stack}-mysql"}
  - {type: aws_security_group,    name: "{installation}-{stack}-mysql"}
  - {type: aws_secretsmanager_secret, name: "the administrator's password, kept by RDS"}

irreversible:                     # stated before apply; each is a sentence a person can act on
  - "Storage only grows. 50 GiB can become 100 GiB, never 20 GiB."
  - "Encryption at rest is set when the server is created."
  - "Deleting the stack keeps a final snapshot; the server itself is gone."

requires:                         # checked before anything is created; each failure names its fix
  - check: target.network.privateSubnets >= 2
    fix: "The target's network needs private subnets in two zones. `differently cloud apply` creates them."

snapshot:                         # run before a migration; returns a name `apply` reports
  command: [aws, rds, create-db-snapshot, --db-instance-identifier, "{name}", --db-snapshot-identifier, "{name}-{stack.version}-{time}"]
  returns: DBSnapshotIdentifier
restore: >-                       # printed with the snapshot's name; never run by Differently
  A snapshot restores into a new instance, never this one. Restore it,
  check the data, then point the stack at it with `existing:`.

outputs:                          # the connection values handed to the application
  host:          {from: module.db_instance_address}
  port:          {value: 3306}
  database:      {from: need.name}
  username:      {from: need.user}
  password:      {secret: true}            # never a Terraform output
  url:           {secret: true, format: "mysql://{username}:{password}@{host}:{port}/{database}"}
  caCertificate: {file: true}
  tls:           {value: verify-full}
```

What each field is for:

| Field | Required | Used by |
| --- | --- | --- |
| `need`, `versions`, `cloud` (or `runtime`) | yes | Choosing the recipe: one match per need, target and provider, or a refusal that names what is missing. |
| `product`, `summary` | yes | The one line per need, in `differently diff`, in the console and in `differently recipes`. The summary is a template over resolved values, so it always states what will exist, not what the profile is called. |
| `reason` | yes | The sentence under the summary. It says why this product and not the obvious alternative. A recipe without one is not reviewed. |
| `profiles` | yes | The preselected values. Every override must have a value in every profile the recipe supports; a profile the recipe leaves out is refused for that need. |
| `overrides` | yes, may be empty | The form: type, limits, help and what a later change does. Types are a closed set: `enum`, `integer`, `boolean`, `window`. No free text reaches a cloud API. |
| `fixed` | yes | "Everything else": the settings that are part of the recipe and are not offered. Each carries its reason. |
| `module`, `inputs` | yes, unless hand-written | The body: a maintained module at a pinned version and the recipe's values as its inputs. A test fails when a profile leaves a module input that matters at the module's default. |
| `creates` | yes | "What will be created", with Terraform's resource type names so it matches the plan. A test compares it with a real plan. `billed` marks what costs money while it exists. |
| `irreversible` | yes, may be empty | What cannot be undone, shown before apply and again in the confirmation. |
| `requires` | no | Preconditions with their fix, checked by `diff` before any cloud call that changes something. |
| `snapshot`, `restore` | for a need that holds data | [What a recipe owes an update](#what-a-recipe-owes-an-update). A recipe with no `snapshot` cannot be named in a release's `update.snapshot` outside `evaluation`. |
| `outputs` | yes | The connection values. The same names for every recipe of one need, so an application never learns which product it got. `secret: true` values exist only in the target's secret store and the cluster's Secret, never in state or in a plan. |

Rules the loader enforces, so a recipe cannot be half-written:

- An override named in a profile must be declared, and the reverse.
- Every `{placeholder}` in `summary` and `creates` resolves.
- All recipes for one need declare the same `outputs` names. That set is the
  need's contract: `mysql` hands out `url`, `host`, `port`, `database`,
  `username`, `password`, `caCertificate`, `tls`; `redis` hands out the
  same without `database`. They are the keys of the Secret the chart reads.
- A need type whose recipe creates nothing in a cloud fits the same shape.
  `type: sandboxes` is supplied by Differently itself (an organization, a
  project, a key and a template through the admin API) and hands out `url`,
  `key`, `organization`, `project`, `template`.
- A recipe has an owner and a review date in its header, and the build fails
  when a review is older than a set age. Opinions go stale: within one year
  MySQL 8.0 became a paid extra on all three clouds, and Azure announced the
  end of its Redis service.
- An override's `change` may differ by cloud, and a recipe may leave an
  override out (Azure's Redis has no `backupDays`). The form shows what the
  chosen target's recipe declares.

`existing:` is the recipe with nothing to create: it has `outputs` (parsed
from the reference the customer gives), `requires` (it must answer, speak
the right major version and offer TLS) and no `creates`.

## Three levels of disclosure

The same three levels in the setup file and in the local console. The file
after each level is exactly what the console writes.

The application is a release: the vendor's Helm chart, published to an OCI
registry, with one small description file inside it, `stack.yaml`, whose
keys are the defaults of the customer's `stacks` entry. It declares each
need by its role, the chart value that switches off the chart's own copy,
and which key of the chart's one Secret takes which part of a connection.
The chart contract ([different-ai/differently#249](https://github.com/different-ai/differently/pull/249))
is the reference for every field; this is the part a recipe meets:

```yaml
# stack.yaml, inside the vendor's chart
needs:
  database:
    type: mysql
    version: "8.4"
    bundled: {value: mysql.enabled}      # the chart's switch for its own copy
  cache:
    type: redis
    optional: true                       # needed only by the sizes and parts that say so
    bundled: {value: redis.enabled}
secret:
  value: secret.existingSecret           # the chart value that takes the Secret's name
  keys:
    DATABASE_URL: {need: database}       # the connection URL
    REDIS_HOST:   {need: cache, field: host}
inputs:
  adminEmail: {description: "The first administrator"}
profiles:                                # only the vendor's own sizes: replicas and limits
  production: {values: {den.replicas: 3}, needs: [cache]}
update:
  from: ">=0.18.0"
  migration: {rolling: false, reversible: false}
```

The vendor says what the application needs and never how large or how
protected. Those are the recipe's, chosen by the stack's `profile` and
adjusted under `needs`, keyed by the need's role (`database`, `cache`). One
set of override names serves every release, and no vendor invents a value
for a database's size. The key names inside `needs` and `update` here are
this page's proposal; the main thread's example settles them.

**Accept.** The stack names the release, the target and the profile, and
gives the answers only the customer has. Nothing is written about a need.

```yaml
stacks:
  openwork:
    release: oci://ghcr.io/different-ai/openwork-release
    version: 0.18.46
    target: aws-prod
    profile: production
    inputs: {address: openwork.acme.com, adminEmail: it@acme.com}
```

`differently diff` and the console show what that means, need by need, from
the recipes: the product, the resolved values, what is created and what
cannot be undone. Upgrading Differently can change a recipe; the diff then
shows the change as any other (`~ stack/openwork/needs/database.backupDays: 7 →
14`) and nothing is applied until it is reviewed.

**Adjust.** A named override, under `needs`, keyed by the need's role.
Only the overrides that differ from the profile are written.

```yaml
stacks:
  openwork:
    release: oci://ghcr.io/different-ai/openwork-release
    version: 0.18.46
    target: aws-prod
    profile: production
    inputs: {address: openwork.acme.com, adminEmail: it@acme.com}
    needs:
      database:
        size: large
        backupDays: 30
```

A key that is not one of the recipe's overrides is an error with
`file:line`, the list of overrides and, when the key is a fixed setting, its
reason: `needs.database.publiclyAccessible: not an override of mysql on aws
(overrides: size, storageGiB, backupDays, highAvailability,
deletionProtection, maintenanceWindow). The network is fixed: private
subnets only.`

**Replace.** The need is supplied by something else: an instance that
already exists, or another provider.

```yaml
stacks:
  openwork:
    release: oci://ghcr.io/different-ai/openwork-release
    version: 0.18.46
    target: aws-prod
    profile: production
    inputs: {address: openwork.acme.com, adminEmail: it@acme.com}
    needs:
      database:
        existing: secret:openwork-database-url    # env:, file: or secret:, never the value
      cache:
        provider: container                    # the chart's bundled Redis, not the cloud's product
```

`existing` and `provider` cannot be set together. With `existing`,
Differently creates nothing for that need and no override applies; it only
checks the instance. `provider` is `managed` (the recipe for the target's
cloud, preselected by `small` and `production`), `container` (the one the
chart bundles, preselected by `evaluation`) or a named provider
such as `planetscale`; that provider's recipe and overrides then apply.

The rest of a stack entry is not about needs: `parts` turns on optional
parts the vendor declares, `values` sets chart values by dotted path (plain
values, never a secret), `secrets.<KEY>` gives a Secret key the vendor left
to the customer as `secret:NAME`, `env:NAME` or `file:/path`, and `files`
adds the customer's own Helm values files, merged last. None of them can change a recipe's fixed settings.

There is deliberately no fourth level. A setting that is neither an override
nor reachable by replacing the need is not available. Someone who needs it
runs their own instance and uses `existing:`; if many people need it, it
becomes an override in the recipe, for everyone.

## The local console

One screen per stack, reached from the installation summary
(`differently console`). It is filled in before the person touches it.

```
OpenWork 0.18.46                                   Target  aws-prod (AWS 1234…9012, us-east-1)
                                                   Profile ( ) evaluation  ( ) small  (•) production

Address      openwork.acme.com                                                 [Change]
First admin  it@acme.com                                                       [Change]

Needs
  MySQL   Amazon RDS for MySQL 8.4, db.m7g.large, 50 GiB, standby in a          [Change]
          second zone, backups kept 14 days
          Plain MySQL with the provider's backups, patching and failover.
  Redis   Amazon ElastiCache for Valkey 8, cache.t4g.small, one replica         [Change]
          Speaks the Redis protocol; the provider's default for new caches.

▸ What will be created (9 resources, 4 billed)
▸ What cannot be undone (3)

                                                        [Review]
```

**One line and one reason per need.** Both come from the recipe's `summary`
and `reason`. Nothing else about a need is on the screen until asked for.

**Change in place.** `Change` opens the need where it is, not on another
page. It shows the recipe's overrides as a form built from their types (a
choice of sizes with the instance class beside each name, a number with its
limits, a switch), each preselected to the profile's value, with what a
later change does ("restarts the database"). Below the form:

- **Everything else**, collapsed: the `fixed` settings with their reasons,
  read only.
- **Use a different one**: *one you already run* (a field that accepts a
  credential reference, and a button that stores a pasted URL as a stored
  secret and writes `secret:NAME`), or *run it in the cluster*. These are
  the replace level.

The summary line updates as a value changes. Choosing another profile
resets nothing the person changed: an override they set stays set and is
marked as theirs.

**What will be created** is `differently diff` for this stack, the same
lines from the same code, not a second description. When the target is
signed in, the lines come from a real plan, put in plain words: "creates a
MySQL 8.4 database, db.m7g.large, with a standby", not
`aws_db_instance.this[0] will be created`. The plan itself is one click
away for those who want it.

**Review, then apply.** `Review` shows three things on one page: the change
to the setup file as a text diff, the diff of resources, and what cannot be
undone. `Apply` is on that page and nowhere else. Applying:

1. writes the choices to `differently.yaml` (or the stack's file in a setup
   folder), in canonical form, before any cloud call;
2. runs the same steps as `differently apply`, with their output;
3. ends with the application's address and first sign-in link, and one
   sentence: "Commit `differently.yaml` to keep this."

`Save without applying` does only step 1, for teams that apply from a
pipeline. The console never holds a choice that is not in the file: closing
the tab loses nothing, and what the file says is what the screen shows when
it opens again.

### Detected, not asked

| Not asked | Read from |
| --- | --- |
| Which cloud, account and region | The stack's `target`. With one target, it is preselected; with none, the console offers the install wizard first. |
| Which product fills a need | The recipe for the target's cloud. |
| Network, subnets and the cluster's security group | The target's cluster, read with the person's cloud sign-in. |
| Which needs the application has, and their versions | `needs` in the chart's `stack.yaml`. |
| Whether a need already exists | `differently cloud inventory` and its ownership labels: a database labelled for this installation and stack is shown as present, not as something to create. |
| Sizes that are unavailable | The cloud's own answer for the region (an instance class not offered there is greyed out with the reason). |
| DNS zone for the address | The zones the sign-in can see that are a suffix of the address. One match is preselected. |
| Profile | `production` when the target's cluster has more than one node and a public address is given; otherwise `small`. The laptop target is always `evaluation`. Shown, and one click to change. |

What is still asked, because only the person knows it: the `inputs` the
release declares, such as the address and the first administrator's email.

### A refusal states the fix

A refusal is a sentence with three parts: what was refused, why, and the
one thing to do. The console puts the fix on a button when it can run it.

| Refused | Shown |
| --- | --- |
| No sign-in for the target's cloud | "Not signed in to AWS account 123456789012. Run `aws sso login --profile acme`, then Refresh." |
| A managed recipe on a target without a cloud | "A laptop has no managed MySQL. Use the one the chart bundles. [Use the bundled one]" |
| `production` with the bundled database | "The bundled database has no backups, so it is not offered for production. Choose the managed database, or one you already run. [Use Amazon RDS]" |
| A size not offered in the region | "db.m7g.large is not available in eu-south-2. `medium` there is db.m6g.large. [Use it]" |
| Another apply is running, or one was interrupted | "The state for openwork on aws-prod is locked by maria@acme.com since 14:02 (apply). If that run is still going, wait. If it was interrupted, run `differently cloud unlock openwork`." |
| Shrinking storage | "Storage only grows: 50 GiB cannot become 20 GiB. To shrink, create a new database and move the data." |
| An `existing:` that does not answer | "openwork-database-url did not answer from the cluster: connection timed out to 10.4.0.12:3306. Check that its network allows the cluster's nodes." The value is never shown. |
| An `existing:` on the wrong version | "The application needs MySQL 8; this server is 5.7.44." |
| A change that replaces the database | "Changing the region creates a new, empty database. Differently does not move data. Restore from a backup into the new one, then point the stack at it with `existing:`." No button. |

### The same thing without a browser

Every screen action has a command, and the screen says which one it ran.
None of these exist yet; `differently diff` and `differently apply` do.

```bash
differently stack add openwork --release oci://ghcr.io/different-ai/openwork-release --version 0.18.46 \
  --target aws-prod --profile production \
  --input address=openwork.acme.com --input adminEmail=it@acme.com   # accept
differently stack set openwork needs.database.size=large needs.database.backupDays=30   # adjust
differently stack set openwork needs.database.existing=secret:openwork-database-url # replace
differently recipes show mysql --target aws-prod --profile production   # the recipe, resolved
differently cloud render                                                # the generated Terraform, for those who want to read it
differently diff                                                        # what the console shows
differently apply --yes
```

`stack add` and `stack set` only edit the setup file, as the console does;
they print the file's diff and create nothing. `-o json` on `recipes show`
and `diff` returns the recipe's fields as they are declared above, which is
also what the console's pages fetch. An agent setting up a stack reads the
same JSON a person sees rendered.

## What does the work

Differently runs no deployment engine of its own. It is the same stance it
takes with sandboxes, where OpenSandbox runs them and Differently decides
where.

| Work | Done by | Differently's part |
| --- | --- | --- |
| Cloud resources: the database, the cache, their private network | OpenTofu or Terraform, running standard files over maintained modules | The recipe: which product and settings, and everything in [the next section](#what-terraform-needs-kept-out-of-sight) |
| Running and updating the application | Helm, with the vendor's chart | The values, the order, and when to stop |
| Secrets in the cluster | A plain Kubernetes Secret by default. With `targets.<name>.secrets: {delivery: external-secrets}`, the [External Secrets Operator](https://external-secrets.io/latest/api/externalsecret/) the customer already runs syncs it from the cloud's secret store. | Generating values, storing them once, never printing them |

What stays Differently's is what none of those engines has: the choices
(recipes and profiles), the checks before anything changes, the order
between cloud and cluster, and one place to see it, the diff and the
console.

The customer's side does not change. The `stacks` entry is as short as
above. `differently diff` shows the plan in plain words. The generated
Terraform is [generated output](../vocabulary.md): it lives in the cache
(`~/.differently/cache/<folder>/rendered/<target>/stacks/<stack>/`), is
never edited and can always be deleted. `differently cloud render` prints
it or writes it somewhere to be read or reviewed.

## The body of a recipe

One body per need per cloud: a root module of a few dozen lines that calls a
maintained module at a pinned version, with the recipe's values as inputs,
plus the few resources the module leaves out.

| | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| **Modules** | [terraform-aws-modules](https://github.com/terraform-aws-modules/terraform-aws-rds): community-maintained ("maintained by Anton Babenko"), not AWS. Apache-2.0. | [Cloud Foundation Toolkit](https://github.com/terraform-google-modules/terraform-google-sql-db): Google LLC's copyright and Google code owners. Apache-2.0. No written support commitment found. | [Azure Verified Modules](https://azure.github.io/Azure-Verified-Modules/help-support/module-support/), Terraform variants: a Microsoft project, issues on GitHub with no response-time commitment. MIT. |
| **MySQL** | `rds` 7.2.2. Needs 1.11.1 or later. Managed master password on by default, encryption on by default, Multi-AZ, deletion protection, backups, subnet group, parameters, storage autoscaling, final snapshot. 8.4 through `engine_version` and `family`; its examples still show 8.0 and none sets `require_secure_transport`. [Verified](https://github.com/terraform-aws-modules/terraform-aws-rds) | `sql-db//modules/mysql` 28.4.0. Needs 1.3 or later. `MYSQL_8_4`, edition, tier, availability, `ssl_mode`, deletion protection, backups with binary logs, final backup on delete, maintenance window and track, Private Service Connect. [Verified](https://github.com/terraform-google-modules/terraform-google-sql-db/blob/main/modules/mysql/variables.tf) | `avm-res-dbformysql-flexibleserver` 0.1.9. Declares 1.3 but uses write-only arguments, so needs 1.11. Needs `azurerm` 4.55 or later and below 5, while the provider is at 5.15. [Verified](https://github.com/Azure/terraform-azurerm-avm-res-dbformysql-flexibleserver). That its inputs cover the recipe (private endpoint, zone-redundant availability, lock, configurations) was read for the Bicep variant and is **unverified** for this one. |
| **Cache** | `elasticache` 1.11.2. Engine `valkey`, cluster mode off by default, encryption in transit and at rest on by default, Multi-AZ with failover, snapshot retention; users and groups in its `user-group` submodule. [Verified](https://github.com/terraform-aws-modules/terraform-aws-elasticache) | `memorystore//modules/valkey` 16.4.1. Mode, authorization mode, TLS mode, node type, replica count, persistence, maintenance window; creates the service connection policy. [Verified](https://github.com/terraform-google-modules/terraform-google-memorystore/blob/main/modules/valkey/variables.tf) | `avm-res-cache-redisenterprise` 0.3.0, on the `azapi` provider only. Needs 1.9 or later. [Verified](https://github.com/Azure/terraform-azurerm-avm-res-cache-redisenterprise). Its inputs for clustering policy, access keys and private endpoints are **unverified** for this variant. |
| **What the recipe adds** | The security group rule from the cluster's nodes, a parameter group with `require_secure_transport`, and every default it does not want set explicitly. | The Private Service Connect endpoint (the module returns only the attachment). The module's track is `canary` and its availability `REGIONAL`; both set explicitly. | `EnterpriseCluster` and version `8.4` set explicitly, if the defaults match the Bicep variant's (`OSSCluster`, `8.0.21`). The provider pinned to 4.x. |
| **On OpenTofu** | No statement of support; OpenTofu appears only under known limitations. | Not mentioned; the module says it is tested on Terraform 1.6 and later (from the cloud standards review, not read here). | **Not tested by the maintainers**, who say they lack the capacity and that authors may use Terraform-only features. [Verified](https://github.com/Azure/Azure-Verified-Modules/discussions/1512) |

OpenTofu 1.13.11 meets every module's version constraint, has the features
they use (write-only arguments, `removed` blocks, provider functions) and
has every provider they need in its registry ([Verified](https://registry.opentofu.org/v1/providers/hashicorp/azurerm/versions)).
That is a reading of constraints and source. **No module was planned or
applied on either tool.** Each recipe's test should run `tofu validate` and
`terraform validate` on the generated files, and raising a module's pin
should not merge without it. That matters most for Azure.

Two gaps:

- **Google Cloud Redis hands over its password outside Terraform.**
  Memorystore for Valkey generates the token, and the resource that reads
  it, `google_memorystore_auth_token`, keeps it in state
  ([source](https://github.com/hashicorp/terraform-provider-google/blob/main/website/docs/r/memorystore_auth_token.html.markdown)).
  The recipe as built does not use it: the token is read with `gcloud`
  ([Redis, as built](#redis)).
- **The Google MySQL module generates a password into state** when it is not
  given one. Whether it accepts a write-only password is **unverified**; if
  not, the recipe sets the administrator on the resource directly.

### Set aside

- **Hand-written CloudFormation for AWS.** It would keep AWS's own
  deployment service and change-set preview with no state to keep. Set
  aside because AWS publishes no maintained module in that format (Quick
  Starts ended; [Verified](https://github.com/aws-quickstart)), so
  Differently would maintain every resource itself, and because one
  language on three clouds is one renderer, one plan format and one set of
  tests.
- **Azure Verified Modules as Bicep, compiled to an ARM template.** It fits
  how `differently cloud apply` deploys Azure today and is the variant
  Microsoft tests. Set aside for the same reason: a second language for one
  cloud.
- **Compose as the application's format, and converting it** with Kompose or
  Compose Bridge. The application arrives as the vendor's chart.

## What Terraform needs, kept out of sight

Terraform brings four things a person usually has to learn. The design is
that they never have to.

**The tool.** OpenTofu or Terraform is a prerequisite, installed by the
person like `helm` and the cloud CLIs. Differently generates standard files
that work with both, uses whichever is installed, and ships neither. The licences, as background:

| | Licence | |
| --- | --- | --- |
| OpenTofu | MPL-2.0, a CNCF Sandbox project | 1.13.11. [Verified](https://github.com/opentofu/opentofu/releases/latest) |
| Terraform | Business Source License 1.1 since 1.6.0, licensor IBM. Use is allowed except offering it to others in competition with IBM's paid versions. | 1.17.3. [Verified](https://github.com/hashicorp/terraform/blob/main/LICENSE) |

Differently redistributes neither; the person installs and runs their own
copy. It requires 1.11 or later of either, the first
with write-only arguments on both ([OpenTofu](https://github.com/opentofu/opentofu/blob/main/website/docs/language/ephemerality/write-only-attributes.mdx)).

- **Detected.** `tofu` or `terraform` on the path. When both are installed,
  a setting chooses (proposed: `DIFFERENTLY_TERRAFORM=tofu|terraform`, and
  `terraform:` in the setup file for a team's choice). The plan's heading
  says which tool and version ran.
- **Reported by `differently doctor`**, with the supported range: "OpenTofu
  1.13.11 (supported: 1.11 or later)", or the refusal with its fix,
  "Neither `tofu` nor `terraform` is installed. Stacks with a managed
  database need one, 1.11 or later: https://opentofu.org/docs/intro/install/".
- **Offered when missing.** `differently doctor`, `diff` and `apply`, the
  local console and the install wizard offer the install as a step, the way
  the wizard offers to create a cluster: the person picks `tofu` or
  `terraform`, sees the exact command, and it runs on their say-so. The
  command is the platform's package manager (for example
  `brew install opentofu`) or the publisher's official installer, never a
  copy Differently carries. Without a terminal to ask in, nothing is
  installed unless a flag asks for it (proposed: `--install-tools`); a
  pipeline installs the tool in its own step. The install commands per
  platform were not checked.
- **Needed only for what uses it.** A stack whose needs are all bundled or
  `existing:` plans nothing in a cloud and does not ask for the tool.
- **Providers are pinned.** The generated folder carries a
  `.terraform.lock.hcl` with every provider's version and checksums, so two
  people, or a person and a pipeline, get the same providers.

**State.** One private bucket per target, created on the first apply with
the cloud's own CLI and labelled like everything else. Each stack's state is
one object in it.

| | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| Where | An S3 bucket: versioning on, public access blocked, encrypted | A Cloud Storage bucket: versioning on, uniform access | A storage account and container, no shared-key access |
| Locking | `use_lockfile = true`, the one setting that works on both tools (OpenTofu 1.10, Terraform 1.11); no DynamoDB table. [Verified](https://developer.hashicorp.com/terraform/language/backend/s3) | Built into the backend. [Verified](https://github.com/opentofu/opentofu/blob/main/website/docs/language/settings/backends/gcs.mdx) | Blob leases; signed in through Entra (`use_azuread_auth`), not a storage key. [Verified](https://github.com/opentofu/opentofu/blob/main/website/docs/language/settings/backends/azurerm.mdx) |

The bucket settings are this design's; the backend pages recommend
versioning and say nothing of public access. `targets.<name>.state` names an
existing bucket for teams that have one. OpenTofu can also encrypt state
before it leaves the machine, with a key in each cloud's key service
([Verified](https://github.com/opentofu/opentofu/blob/main/website/docs/language/state/encryption.mdx));
Terraform has no documented equivalent, so it is not relied on.

**Passwords stay out of state.** The rule: no recipe output is a secret.

| | How |
| --- | --- |
| RDS administrator | RDS generates and keeps it in Secrets Manager; state holds only the secret's ARN. [Verified](https://github.com/hashicorp/terraform-provider-aws/blob/main/website/docs/r/db_instance.html.markdown) |
| Cloud SQL and Azure MySQL administrator | Neither cloud manages one. An ephemeral random password passed to a write-only argument (`root_password_wo`, `administrator_password_wo`), which state never stores. [Verified](https://github.com/hashicorp/terraform-provider-google/blob/main/website/docs/r/sql_user.html.markdown), [Azure](https://github.com/hashicorp/terraform-provider-azurerm/blob/main/website/docs/r/mysql_flexible_server.html.markdown). Writing it to the cloud's secret store in the same run needs a write-only argument there too, which is **unverified**. |
| The application's database user | Generated by the one-time job in the cluster. Terraform never sees it. |
| ElastiCache user | `passwords_wo`; the plain `passwords` argument is stored in state. [Verified](https://github.com/hashicorp/terraform-provider-aws/blob/main/website/docs/r/elasticache_user.html.markdown) |
| Azure Managed Redis keys, Memorystore token | Generated by the cloud. Read after apply with the cloud's CLI, not declared as outputs. The commands are **unverified**. |
| A bucket's access key or HMAC key | Made at apply with the cloud's CLI (`aws iam create-access-key`, `gcloud storage hmac create`) and written into the stack's Secret only; never a Terraform resource. The updater in the cluster makes none. [Object storage](#object-storage) |

A test fails any recipe whose plan or state holds a value marked secret.

**A locked or interrupted state.** Differently reads the tool's lock error
(who, when, which operation; [source](https://github.com/opentofu/opentofu/blob/main/internal/command/clistate/state.go))
and says it in one sentence with the one fix, as in the refusals above. A
first interrupt lets the tool finish and write state; Differently never
sends a second. After an interrupted run, the next `differently diff` plans
again and shows what is left to do.

## Access

Always the account and location the target names, and nothing wider.

| Where | AWS | Google Cloud | Azure |
| --- | --- | --- | --- |
| A person's machine | The `aws` CLI's session and profile, which the provider reads from the same files. `allowed_account_ids` set to the target's account, so a wrong sign-in is refused before anything is planned. [Verified](https://github.com/hashicorp/terraform-provider-aws/blob/main/website/docs/index.html.markdown) | **A separate step.** The provider uses application-default credentials, which `gcloud auth login` does not create: `gcloud auth application-default login` does. [Verified](https://github.com/hashicorp/terraform-provider-google/blob/main/website/docs/guides/provider_reference.html.markdown). Differently detects that they are missing and says so with the command. Not needed when Infrastructure Manager runs the plan. | The `az` session; `subscription_id` set to the target's account. [Verified](https://github.com/hashicorp/terraform-provider-azurerm/blob/main/website/docs/guides/4.0-upgrade-guide.html.markdown) |
| A pipeline | `aws-actions/configure-aws-credentials` v6, a role assumed through GitHub's federated identity | `google-github-actions/auth` v3, workload identity federation | `azure/login` v3 with `ARM_USE_OIDC` |

With `delivery: external-secrets`, the operator in the cluster needs its
own access to the cloud's secret store, through the cluster's workload
identity (EKS Pod Identity or IRSA, GKE Workload Identity, Azure workload
identity). The operator is at 2.15.0, supports only its current minor, and
is a CNCF Sandbox project; these come from the cloud standards review and
were not read here. That is why it is an opt-in for teams that already run
it, not something Differently installs.

In a pipeline the credentials come from the environment and no key is
stored; the pipeline installs the tool itself, for example with
`opentofu/setup-opentofu` v2. Differently reads
the same variables the providers do and adds none of its own.

**Google Cloud may keep Infrastructure Manager as the runner.** It is how
`differently cloud apply` deploys there today: no application-default
credentials, and Google keeps and locks the state. Its limits: it runs
Terraform only, 1.5.7 unless a paid 1.16.5 is chosen
([Verified](https://docs.cloud.google.com/infrastructure-manager/docs/infra-manager-terraform)),
and it needs a service account. Both Google modules run on 1.5.7, but
write-only arguments do not, so on the default version the administrator's
password would sit in the state Google keeps. This page recommends running
OpenTofu directly for recipes on Google Cloud as on the others, and leaves
the choice as open question 4.

## Where a recipe meets the chart

The application is the vendor's Helm chart, and an update is a Helm upgrade.
A recipe and the chart meet at one place, a Secret, and know nothing else
about each other.

### The chart contract

What a vendor's chart must do to be a release. Each item is something Helm
charts already do.

| The chart | So that |
| --- | --- |
| Reads each need's connection from an existing Secret, named by a value | The same chart runs on any cloud and on a database the customer already has |
| Can switch off the database or cache it bundles, by a value | A managed one replaces it without a fork ([the convention](https://github.com/bitnami/charts/tree/main/bitnami/wordpress): `mariadb.enabled=false` and an existing secret) |
| Runs its migration as a `pre-upgrade` hook | It finishes before any container changes ([hooks](https://helm.sh/docs/topics/charts_hooks/)) |
| Has readiness and liveness checks on every service | "Healthy" means something when the upgrade ends |
| Pins its images by digest | The version that was reviewed is the one that runs |
| Ships a `values.schema.json` | A wrong value is refused before anything is deployed ([charts](https://helm.sh/docs/topics/charts/)) |
| Carries `stack.yaml`: its needs, inputs, generated secrets and update paths | Differently can show the pre-filled screen without code for this application |

`differently release check CHART` would report each item with the line that
fails it. It does not exist.

### The join

1. **A recipe takes the cluster's network as input**: the VPC or virtual
   network, its private subnets and the nodes' security group, read from the
   target's cluster. That is what makes the database reachable from the
   cluster and from nowhere else.
2. **Every recipe returns the same named outputs**, whatever is behind it:
   `url`, `host`, `port`, `database`, `username`, `password`,
   `caCertificate`, `tls`. A managed database, the bundled one and an
   `existing:` reference are indistinguishable from here on.
3. **Differently stores them.** The values go to the target's secret store
   (Secrets Manager, Secret Manager or Key Vault) and into the one
   Kubernetes Secret the chart reads, under the keys `stack.yaml` maps
   (`secret.keys`): a whole connection URL, or one field of it. With
   `delivery: external-secrets`, Differently writes only the cloud secret
   and an `ExternalSecret` that produces the same Kubernetes Secret, so the
   cluster never receives a value from the person's machine.
4. **Differently sets the chart values `stack.yaml` names**: each need's
   bundled copy off (`mysql.enabled: false`) and the Secret's name
   (`secret.existingSecret`). Which variable each service reads from which
   key is the chart's business.

The two lifecycles are separate, and the diff shows which one a change
belongs to:

```
stack/openwork
  cloud   ~ needs/database.size: medium → large      db.m7g.large → db.m7g.xlarge   restarts the database
  cloud   ~ needs/database.backupDays: 14 → 30                                      online
  helm    ~ version: 0.18.46 → 0.18.47               migration runs first; den and web restart
```

- **An update of the application is a Helm upgrade.** It plans and applies
  no recipe. A database is not touched because the application's version
  changed.
- **A recipe change is a cloud-side change.** It is planned and applied by
  Terraform, and its line says whether the database restarts, fails over or
  is replaced, from the override's `change` checked against the plan. The
  chart is not upgraded unless an output changed, and then only the Secret
  and the services that read it.
- **`helm rollback` returns the release to a previous revision, not the
  data** ([Helm](https://helm.sh/docs/overview/)). That is why the next
  section exists.

## What a recipe owes an update

A release says what its update needs in `stack.yaml`: `update: {from,
migration: {rolling, reversible}}`. The check finds the migration job
itself, and a snapshot before an update is always taken, so neither is
declared. Two things are the recipe's to supply.

**A snapshot before a migration.** For every database need, apply runs the recipe's `snapshot` operation after the
checks and before the Helm upgrade whose hook migrates, waits for it to complete, and
names it in the report: "Snapshot `acme-openwork-mysql-0-18-47-20261202`
taken before migrating." The step can be skipped only in `evaluation`. If
the snapshot fails, the update stops with nothing changed.

| Need filled by | Snapshot operation | Restores into |
| --- | --- | --- |
| Amazon RDS | `aws rds create-db-snapshot` | A new instance only. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_RestoreFromSnapshot.html) |
| Cloud SQL | `gcloud sql backups create` | The same instance, overwriting it, or another. [Verified](https://docs.cloud.google.com/sql/docs/mysql/backup-recovery/restoring) |
| Azure Database for MySQL | `az mysql flexible-server backup create` | A new server only. [Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-backup-restore) |
| ElastiCache | `aws elasticache create-snapshot` | A new replication group. [Verified](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/backups-restoring.html) |
| Memorystore for Valkey | `gcloud memorystore instances backup` | A new instance. [Verified](https://docs.cloud.google.com/memorystore/docs/valkey/manage-backups) |
| Azure Managed Redis | `az redisenterprise database export`, to blob storage. A preview command, and it needs a storage account the recipe does not create today. [Verified](https://learn.microsoft.com/en-us/cli/azure/redisenterprise/database) | An import into a database |
| The bundled MySQL | `mysqldump --single-transaction` in a one-time job, to a second volume claim (design; the option is [documented](https://dev.mysql.com/doc/refman/8.4/en/mysqldump.html), its limits with schema changes were not read) | The same server, by loading the dump |
| `existing:` | None. Differently cannot snapshot what it did not create. | The update says so and asks for confirmation that a backup exists. |

**A restore procedure.** Rolling back data is never automatic. A failed
update returns the containers to the previous
version and leaves the database as the migration left it. If the data must
go back too, a person does it, and the recipe's `restore` text is what they
are given, with the snapshot's name filled in. On five of the six managed
products a restore creates a new instance, so the procedure is the same
three steps: restore the named snapshot into a new instance, check it, and
point the stack at it with `existing:` (or adopt it, open question 10).
Differently prints the cloud's command for the first step and runs none of
it.

## Open questions

1. **Do clusters move to Terraform too?** Today `differently cloud apply`
   creates clusters with CloudFormation, Infrastructure Manager and an ARM
   template, and the default path needs no Terraform. Recipes in Terraform
   beside clusters in three other formats is two ways to do one kind of
   thing. Moving clusters gives one language and one state bucket per
   target, and costs the "no OpenTofu needed" promise for everyone, not only
   those who deploy an application. Not decided here. One constraint
   already known: the Azure cluster module that `differently cloud render
   --format terraform` writes asks for `azurerm` 5, and the Azure MySQL
   module asks for below 5. A configuration holds one version of a provider,
   so on Azure the cluster and the database cannot share a configuration.
   This page keeps each stack in its own configuration and state, which
   avoids it. Found by the cloud standards review; nothing was run.
2. **Two words are taken.** In the [vocabulary](../vocabulary.md), *profile*
   is a sandbox's size and *provider* is the company whose product runs
   sandboxes. Here a profile is `evaluation`, `small` or `production`, and a
   provider is who supplies a need. The example writes *stack profile* where
   a sandbox profile is nearby; the vocabulary page should say so. Rule 2 asks for a qualifier (*stack
   profile*).
3. **Who creates the application user.** The job described under MySQL is
   the only part of a database recipe that is not the provider's format. The
   alternative is handing the application the administrator, which is
   simpler and breaks on RDS's rotation unless rotation is turned off.
4. **The runner on Google Cloud.** OpenTofu run directly, as on the other
   clouds (one path, write-only passwords, a separate sign-in step), or
   Infrastructure Manager (no extra sign-in, Google keeps the state,
   Terraform 1.5.7 unless paid for, and a password in that state). This page
   recommends the first.
5. **Cloud SQL edition for `production`.** Enterprise Plus has the higher
   SLA and near-zero maintenance downtime and starts at 2 vCPU and 16 GB.
   The recipe uses Enterprise everywhere. An `edition` override would be the
   first cloud-specific one.
6. **Redis backups on Azure and Google Cloud.** Azure has none to schedule.
   Either the recipe says so plainly, as it does now, or it owns an export
   job.
7. **Recipe changes on upgrade.** A new Differently may change a recipe. The
   design shows that as a diff and applies nothing unasked. Should the setup
   file be able to pin a recipe's revision for those who want no surprises?
8. **Cost.** "About twice the price" is the only cost statement. A monthly
   estimate per need would make the profile choice easier and needs each
   cloud's price API, or a table that goes stale.
9. **Detecting the profile.** The rule in "Detected, not asked" is a guess
   to argue with, not a finding.
10. **Adopting a restored database.** After a restore into a new instance,
    `existing:` works but gives up the recipe's management. Importing the
    new instance into the recipe's deployment (a Terraform
    import block) keeps it and is more to build.
11. **One lock file for two tools.** The two tools fetch providers from
    different registries. Whether one generated `.terraform.lock.hcl` is
    accepted unchanged by both was not checked.
12. **Settled: the Google Cloud Redis recipe does not wait on a provider
    release.** It uses Memorystore for Valkey with token authentication and
    reads the token with `gcloud`, so no resource that returns it is needed.

## What was not examined

- Nothing was created, planned or validated in any cloud. No Terraform was
  written or run on either tool, and no module was planned or applied.
  Setting and argument names come from the providers' and modules' pages on
  2026-12-02.
- Marked unverified above: binary log retention for Cloud SQL for MySQL;
  a backup schedule and replica zones for Memorystore for Valkey; whether
  Google recommends Valkey for new work; whether Infrastructure Manager
  fetches registry modules; the inputs of the two Azure Terraform modules;
  whether the Google MySQL module takes a write-only password; write-only
  arguments on the clouds' secret-store resources; the commands that read
  Azure Managed Redis keys and the Memorystore token; whether Terraform has
  an equivalent of OpenTofu's state encryption; `mysqldump`'s limits during
  schema changes; whether ElastiCache Serverless works with a non-cluster client;
  the RDS `t4g` figures and maintenance window format (read from a summary);
  the Azure Managed Redis size names; SLA percentages for Azure; the end
  dates of MySQL 8.4 support upstream.
- Two provider pages contradict each other and the recipe takes the
  cautious reading: whether Cloud SQL storage can shrink, and whether a
  deleted Azure MySQL server's backups survive.
- Prices, quotas and which regions offer each size.
- Email and other needs; providers that are not
  a cloud's own (PlanetScale and the like); a Docker host as a target.
- Moving data: from a container to a managed database when a stack leaves
  `evaluation`, or between clouds. The design refuses and says so.
- Whether OpenWork's drivers work with MySQL 8.4's default authentication
  and with Valkey. Nothing was run against either.
- The chart contract was not checked against a real chart, OpenWork's
  included.
- The local console pages as they are today were read for their structure
  (the install wizard's review card and planned resources list); no screen
  was built or tested with a person.
