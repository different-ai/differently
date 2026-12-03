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
| How the application authenticates | A username and a generated password over TLS, delivered as a secret in the target's secret store. | The application is an unmodified Compose service that reads a URL. Cloud identity tokens (IAM, Entra) expire in minutes and need a driver or a sidecar that knows the cloud. |
| Encryption at rest | On, with the provider's key. | On AWS and with customer keys everywhere, it can only be set at creation. |
| TLS | Required by the server, and the CA handed to the application. | A server that also accepts plaintext is one mistyped URL from using it. |
| Version | The major the application asks for, at the provider's newest minor, with automatic minor upgrades in the maintenance window. | A database that is never patched is the usual outcome of making patching a choice. |
| Ownership | Every resource carries `managed-by=differently`, `differently-installation` and the stack's name. | `differently cloud inventory` finds them, and `diff` can tell "present" from "someone else's". |

Customer-managed keys, cross-region replicas, read replicas and public
addresses are out of the recipes on purpose. Someone who needs one runs
their own instance and uses `existing:`.

### What a profile means for a need

| Profile | For | Needs are supplied by | Availability | Protection |
| --- | --- | --- | --- | --- |
| `evaluation` | Trying it. Not for data anyone would miss. | A container in the cluster, on every target. The managed recipe is available by writing `provider: managed`. | One copy | None: deleting the stack deletes the data |
| `small` | A team | The target cloud's managed product | One zone | Backups, deletion protection |
| `production` | A company | The target cloud's managed product | A standby in a second zone, automatic failover | Longer backups, deletion protection |

### MySQL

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
| **Backups** | Automated backups kept `backupDays` (0 to 35; CloudFormation's default is 1). Point-in-time restore to within about five minutes, always into a new instance. [Verified](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_PIT.html) | `backupDays` daily backups (1 to 365, default 7) and binary logs for point-in-time restore, always into a new instance. [Verified](https://docs.cloud.google.com/sql/docs/mysql/backup-recovery/backing-up). The log retention limit for MySQL is **unverified** (7 days assumed). | Kept `backupDays` (1 to 35, default 7); restore always creates a new server. [Verified](https://learn.microsoft.com/en-us/azure/mysql/flexible-server/concepts-backup-restore) |
| **On delete** | `DeletionProtection`, and `DeletionPolicy: Snapshot` so removing the stack leaves a final snapshot. [Verified](https://docs.aws.amazon.com/AWSCloudFormation/latest/TemplateReference/aws-resource-rds-dbinstance.html) | `deletion_protection_enabled`, and a final backup on delete kept 30 days. [Verified](https://docs.cloud.google.com/sql/docs/mysql/deletion-protection) | No deletion-protection flag exists: a `CanNotDelete` management lock. Deleting the server deletes its backups; one page says a deleted server is restorable for five days, another says not. **Conflicting**, treated as gone. |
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
an administrator. The recipe then runs one job in the cluster, as that
administrator, that creates the database and one user limited to it with a
generated password, and stores the URL in the target's secret store. The
application gets that user. This keeps RDS's seven-day rotation of the
master password away from the application, and makes `outputs` the same on
every cloud. It is the largest piece of the recipe that is Differently's own
code and not the provider's format.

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
(`EnterpriseCluster` and access keys on Azure, cluster mode disabled
everywhere) decide whether an unmodified application can connect at all.

### In the cluster

The `provider: container` recipes, the default for `evaluation` and the
only choice on a target that has no cloud.

| | MySQL | Redis |
| --- | --- | --- |
| **Image** | `mysql:8.4`, the Docker Official Image, pinned by digest. Not `mysql:lts`, which now means 9.7. [Verified](https://github.com/docker-library/docs/blob/master/mysql/README.md) | `valkey/valkey:8`, pinned by digest: BSD-licensed, and the same engine the AWS and Google Cloud recipes supply. It is the Valkey project's image, not a Docker Official Image. [Verified](https://hub.docker.com/r/valkey/valkey). Redis 7.4 and later are under RSALv2, SSPLv1 or AGPLv3 ([Redis licenses](https://redis.io/legal/licenses/)). |
| **Runs as** | A StatefulSet of one with a volume claim (on a Docker target, one container and a named volume). Deleting the StatefulSet keeps the claim by default. [Verified](https://kubernetes.io/docs/concepts/workloads/controllers/statefulset/) | The same |
| **Network** | A ClusterIP service; a NetworkPolicy that admits the stack's own pods | The same |
| **Identity** | `MYSQL_ROOT_PASSWORD_FILE`, `MYSQL_DATABASE`, `MYSQL_USER` and `MYSQL_PASSWORD_FILE` from generated secrets. [Verified](https://github.com/docker-library/docs/blob/master/mysql/README.md) | A password for the default user, from a generated secret. [Verified](https://github.com/valkey-io/valkey/blob/unstable/valkey.conf) |
| **TLS** | `require_secure_transport=ON` with the certificate MySQL generates at first start. The connection is encrypted; the server's identity cannot be verified with that certificate, so `outputs.tls` is `required`, not `verify-full`. [Verified](https://dev.mysql.com/doc/refman/8.4/en/creating-ssl-rsa-files-using-mysql.html) | None. Plaintext inside the cluster, limited by the NetworkPolicy. `outputs.tls` is `off`. |
| **Availability** | One copy | One copy |
| **Backups** | None | None; `appendonly yes` so a restart keeps the data |
| **Overrides** | `storageGiB` (default 5) | none |
| **Profiles** | `evaluation` only. `small` and `production` refuse it for MySQL because it has no backups. | Every profile: a cache can be rebuilt. |

### Fixed, or a named override

| | MySQL | Redis |
| --- | --- | --- |
| Overrides | `size`, `storageGiB`, `backupDays`, `highAvailability`, `deletionProtection`, `maintenanceWindow` | `size`, `highAvailability`, `backupDays` (where the provider has backups), `maintenanceWindow` |
| Fixed | Product, edition, engine version, network, authentication, TLS, encryption, storage type and autogrow, minor upgrades, what happens on delete, ownership labels | Product, engine, single address, network, authentication, TLS, encryption, ownership labels |

An override exists when a reasonable customer's answer differs from the
profile's and the answer is a number, a switch or one of three names. A
setting whose wrong value loses data or exposes it is fixed.

## The shape of a recipe

A recipe is data, compiled into the CLI, with one renderer per native format
behind it. Everything a person sees about a need comes from the fields
below, so the CLI and the local console render any recipe with no code that
knows what MySQL is.

```yaml
# recipes/mysql/aws.yaml (compiled in; not something a customer writes)
need: mysql                       # the kind of need this fills
versions: ["8.4"]                 # majors it can supply; a request for another is refused
cloud: aws                        # the target cloud; `container` recipes say `runtime: kubernetes`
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

creates:                          # what `diff` and the console list, in the native format's own type names
  - {type: "AWS::RDS::DBInstance",      name: "{installation}-{stack}-mysql", billed: hourly}
  - {type: "AWS::RDS::DBSubnetGroup",   name: "{installation}-{stack}-mysql"}
  - {type: "AWS::EC2::SecurityGroup",   name: "{installation}-{stack}-mysql"}
  - {type: "AWS::SecretsManager::Secret", name: "{installation}/{stack}/mysql"}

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
  host:          {from: "DBInstance.Endpoint.Address"}
  port:          {value: 3306}
  database:      {from: need.name}
  username:      {from: need.user}
  password:      {secret: true}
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
| `profiles` | yes | The preselected values. Every override must have a value in every profile the recipe supports; a profile the recipe leaves out is refused for that need (a container has no `production`). |
| `overrides` | yes, may be empty | The form: type, limits, help and what a later change does. Types are a closed set: `enum`, `integer`, `boolean`, `window`. No free text reaches a cloud API. |
| `fixed` | yes | "Everything else": the settings that are part of the recipe and are not offered. Each carries its reason. |
| `creates` | yes | "What will be created", with the native format's type names so it matches the cloud's own preview. `billed` marks what costs money while it exists. |
| `irreversible` | yes, may be empty | What cannot be undone, shown before apply and again in the confirmation. |
| `requires` | no | Preconditions with their fix, checked by `diff` before any cloud call that changes something. |
| `snapshot`, `restore` | for a need that holds data | [What a recipe owes an update](#what-a-recipe-owes-an-update). A recipe with no `snapshot` cannot be named in a release's `update.snapshot` outside `evaluation`. |
| `outputs` | yes | The connection values. The same names for every recipe of one need, so an application never learns which product it got. `secret: true` values exist only in the target's secret store. |

Rules the loader enforces, so a recipe cannot be half-written:

- An override named in a profile must be declared, and the reverse.
- Every `{placeholder}` in `summary` and `creates` resolves.
- All recipes for one need declare the same `outputs` names. That set is the
  need's contract: `mysql` hands out `url`, `host`, `port`, `database`,
  `username`, `password`, `caCertificate`, `tls`; `redis` hands out the
  same without `database`. A release reads one by environment name:
  `{need: database}` is the `url`, `{need: database, field: host}` another.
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

The application is a release: the vendor's Compose files, plain Compose
with nothing of Differently's in them, and one file beside them,
`stack.yaml`, whose keys are the defaults of the customer's `stacks` entry.
`stack.yaml` declares each need by its role, and which Compose service fills
it as a container:

```yaml
# release/stack.yaml, written by the vendor
needs:
  database: {type: mysql, version: "8.4", service: mysql}
  cache:    {type: redis, service: redis, in: compose.cache.yaml}
values:                                    # by environment name
  OPENWORK_DATABASE_URL: {need: database}             # the recipe's `url`
  OPENWORK_DATABASE_CA:  {need: database, field: caCertificate}
  OPENWORK_REDIS_URL:    {need: cache}
profiles:                                  # only which of its own files a profile uses
  production: {files: [compose.yaml, compose.cache.yaml, compose.production.yaml]}
```

The vendor says what the application needs and never how large or how
protected. Those are the recipe's, chosen by the stack's `profile` and
adjusted under `needs`, keyed by the need's role (`database`, `cache`). When
a recipe or `existing:` fills a need, the Compose service named by `service`
is not deployed. One set of override names serves every release, and no
vendor invents a variable for a database's size.

**Accept.** The stack names the release, the target and the profile, and
gives the answers only the customer has. Nothing is written about a need,
and no list of files: the release's `stack.yaml` says which of its files
each profile uses.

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
        provider: container                    # the release's own Redis container, not the cloud's product
```

`existing` and `provider` cannot be set together. With `existing`,
Differently creates nothing for that need and no override applies; it only
checks the instance. `provider` is `managed` (the recipe for the target's
cloud, preselected by `small` and `production`), `container` (the Compose
service the release names, preselected by `evaluation`) or a named provider
such as `planetscale`; that provider's recipe and overrides then apply.

The rest of a stack entry is not about needs: `parts` turns on optional
parts the vendor declares, `values` sets a variable to a string or to
`{from: secret:NAME}`, and `files` adds the customer's own Compose
overrides, merged last. None of them can change a recipe's fixed settings.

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
signed in, it includes the cloud's own preview (a CloudFormation change set,
an Infrastructure Manager preview, `az deployment what-if`), as
`differently cloud apply` shows today.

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
| Network, subnets and the cluster's security group | The outputs of the target's own deployment (the stack `differently cloud apply` created), read with the person's cloud sign-in. |
| Which needs the application has, and their versions | `needs` in the release's `stack.yaml`. |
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
| A managed recipe on a target without a cloud | "A laptop has no managed MySQL. Run it in a container. [Use a container]" |
| `production` with a container database | "The container recipe has no backups, so it is not offered for production. Choose the managed database, or one you already run. [Use Amazon RDS]" |
| A size not offered in the region | "db.m7g.large is not available in eu-south-2. `medium` there is db.m6g.large. [Use it]" |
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
| Cloud resources: the database, the cache, their network | Each cloud's deployment service, through the CLI the person is signed in to: CloudFormation, Infrastructure Manager, an ARM deployment | The recipe: which product and settings, rendered as that cloud's file |
| Running and updating the application's containers | Helm | The values, the order, and when to stop |
| Secrets in the cluster | A plain Kubernetes Secret by default. With `targets.<name>.secrets: {delivery: external-secrets}`, the [External Secrets Operator](https://external-secrets.io/latest/api/externalsecret/) the customer already runs syncs it from the cloud's secret store. | Generating values, storing them once, never printing them |
| On a laptop | `docker compose` | Nothing |

What stays Differently's is what none of those engines has: the choices
(recipes and profiles), the checks before anything changes, the order
between cloud and cluster, and one place to see it, the diff and the
console.

## The body of a recipe

A recipe decides the settings. It does not have to be the code that turns
them into resources. Where a cloud publishes maintained modules in the
format `differently cloud apply` already deploys, the module is the body and
the recipe is the inputs chosen for each profile.

| | Google Cloud | Azure | AWS |
| --- | --- | --- | --- |
| **Maintained modules** | Cloud Foundation Toolkit: Terraform, Apache-2.0, Google LLC's copyright and Google code owners. No written support commitment was found. [Verified](https://github.com/terraform-google-modules/terraform-google-sql-db) | Azure Verified Modules: Bicep, "an open-source Microsoft project with dedicated engineers", issues handled on GitHub with no response-time commitment. [Verified](https://azure.github.io/Azure-Verified-Modules/help-support/module-support/) | None from AWS in CloudFormation's format. Quick Starts ended and their RDS template is archived ([Verified](https://github.com/aws-quickstart)). The maintained modules are the community's Terraform AWS modules ([RDS](https://github.com/terraform-aws-modules/terraform-aws-rds), [ElastiCache](https://github.com/terraform-aws-modules/terraform-aws-elasticache)). |
| **Fits how apply deploys today** | Yes. Infrastructure Manager runs Terraform, 1.5.7 by default, and both modules need 1.3 or later. [Verified](https://docs.cloud.google.com/infrastructure-manager/docs/terraform-version-deprecation) | Yes, compiled. Bicep modules compile into one ARM template with nested templates ([Verified](https://learn.microsoft.com/en-us/azure/azure-resource-manager/bicep/bicep-cli)), which is what `az deployment sub create --template-file azuredeploy.json` takes today. | No. Apply deploys CloudFormation, and AWS has no service that runs Terraform and keeps its state ([Verified](https://docs.aws.amazon.com/servicecatalog/latest/adminguide/getstarted-terraform-engine.html): Service Catalog's Terraform products need an engine you install). |
| **MySQL** | `sql-db//modules/mysql` 28.4.0. Takes `MYSQL_8_4`, edition, tier, availability, `ssl_mode`, deletion protection, backups with binary logs and retention, final backup on delete, maintenance window and track, Private Service Connect. [Verified](https://github.com/terraform-google-modules/terraform-google-sql-db/blob/main/modules/mysql/variables.tf) | `avm/res/db-for-my-sql/flexible-server` 0.11.2. Takes `8.4`, SKU, zone-redundant availability, backup retention, public access off, a private endpoint with its DNS zone group, maintenance window, autogrow, server configurations, a lock. [Verified](https://github.com/Azure/bicep-registry-modules/blob/main/avm/res/db-for-my-sql/flexible-server/main.bicep) | The raw resource types cover the recipe: `ManageMasterUserPassword` with the secret's ARN as an attribute, parameter group family `mysql8.4`. [Verified](https://docs.aws.amazon.com/AWSCloudFormation/latest/TemplateReference/aws-resource-rds-dbinstance.html) |
| **Cache** | `memorystore//modules/valkey` 16.4.1. Takes mode, authorization mode, TLS mode, node type, replica count, persistence, maintenance window, and creates the service connection policy. [Verified](https://github.com/terraform-google-modules/terraform-google-memorystore/blob/main/modules/valkey/variables.tf) | `avm/res/cache/redis-enterprise` 0.5.2. Covers Azure Managed Redis sizes, clustering policy, access keys, availability, public access, private endpoints, persistence. [Verified](https://github.com/Azure/bicep-registry-modules/blob/main/avm/res/cache/redis-enterprise/main.bicep) | `AWS::ElastiCache::ReplicationGroup` accepts `Engine: valkey`; users and user groups accept it too. [Verified](https://docs.aws.amazon.com/AWSCloudFormation/latest/TemplateReference/aws-resource-elasticache-replicationgroup.html) |
| **What the recipe still writes** | The Private Service Connect endpoint for Cloud SQL (the module returns only the attachment). Every default that differs from the recipe, set explicitly: the module's track is `canary` and its availability `REGIONAL`. | A subscription-scope wrapper (both modules deploy into a resource group). The secret-store write: the Redis module returns keys as secure outputs and no longer exports them to Key Vault. `EnterpriseCluster` and version `8.4` set explicitly: the modules default to `OSSCluster` and `8.0.21`. | All of it. |
| **Gaps** | The Valkey token cannot be read with a released provider: the resource `google_memorystore_auth_token` was merged on 18 November 2026 and is not in 8.12.0, the latest release ([source](https://github.com/hashicorp/terraform-provider-google/blob/main/website/docs/r/memorystore_auth_token.html.markdown)). Until it ships, the Google Cloud Redis recipe cannot hand over a password. Whether Infrastructure Manager fetches modules from the public registry is **unverified**. | The compiled template embeds the Bicep version and a hash, so the same module compiled by two Bicep versions differs. Byte-for-byte repeatable output is **unverified**. | No maintained body to follow in the native format. |

How each would be used:

- **Google Cloud.** The rendered `main.tf` calls the module at a pinned
  version with the recipe's inputs. If Infrastructure Manager cannot fetch
  from the registry, the pinned module's source is rendered into the same
  folder that `--local-source` already uploads; the licence allows it.
- **Azure.** Compile the pinned module once, when Differently is built, and
  embed the resulting template. Render then places it as a nested deployment
  inside `azuredeploy.json`, as the AKS cluster already is, with the
  recipe's values as its parameters. Apply needs neither Bicep nor the
  registry at run time, render stays deterministic, and what-if works as
  today. The alternative, rendering a `.bicep` file and letting `az` compile
  it at deploy, is simpler to build but fetches modules on every apply and
  adds a tool. Not tried: no module was compiled.
- **AWS.** Two options.
  1. *Write the recipe in CloudFormation*, with the community module's
     choices as the checklist. It keeps one deployment path per cloud, the
     change-set preview, and no state for the customer to keep. The cost is
     that Differently maintains about a dozen resources per recipe itself.
  2. *Add a Terraform path for AWS* and use the community modules. It gives
     a maintained body, at the price of the customer running OpenTofu and
     keeping state, which is what "Differently needs no OpenTofu" exists to
     avoid, and of depending on modules one person maintains.

  **Recommended: the first.** The second remains available where it already
  belongs: `differently cloud render --format terraform`, for teams that run
  Terraform themselves, can call the community modules with the same inputs.
  A test should hold the CloudFormation recipe to the module's defaults that
  matter (encryption on, managed master password, private subnets) so the
  two do not drift.

The modules do not change what a recipe declares. `creates` lists what the
module creates, read from the cloud's own preview in a test, not typed by
hand. A recipe pins its module's version, and raising the pin is a recipe
change that shows in `differently diff` like any other.

## Where a recipe meets Helm

The application's containers run from a Helm chart, and an update is a Helm
upgrade. A recipe and the chart meet at one place, a Secret, and know
nothing else about each other.

1. **A recipe takes the cluster's network as input**: the VPC or virtual
   network, its private subnets and the nodes' security group, read from the
   target's own deployment. That is what makes the database reachable from
   the cluster and from nowhere else.
2. **Every recipe returns the same named outputs**, whatever is behind it:
   `url`, `host`, `port`, `database`, `username`, `password`,
   `caCertificate`, `tls`. A managed database, a container and an
   `existing:` reference are indistinguishable from here on.
3. **Differently stores them.** The values go to the target's secret store
   (Secrets Manager, Secret Manager or Key Vault) and to a Kubernetes Secret
   named for the stack and the need, such as `openwork-database`, with one
   key per output. With `delivery: external-secrets`, Differently writes
   only the cloud secret and an `ExternalSecret` that produces the same
   Kubernetes Secret, so the cluster never receives a value from the
   person's machine.
4. **The chart reads the Secret by name.** The release's `values` say which
   variable gets which output (`OPENWORK_DATABASE_URL: {need: database}`);
   that becomes a `secretKeyRef` on the services that use it. The Compose
   service the need replaces (`service: mysql`) is left out of the chart, as
   charts conventionally do with `mysql.enabled: false` and an existing
   secret ([an example of the convention](https://github.com/bitnami/charts/tree/main/bitnami/wordpress)).

The two lifecycles are separate, and the diff shows which one a change
belongs to:

```
stack/openwork
  cloud   ~ needs/database.size: medium → large      db.m7g.large → db.m7g.xlarge   restarts the database
  cloud   ~ needs/database.backupDays: 14 → 30                                      online
  helm    ~ version: 0.18.46 → 0.18.47               den, web restart; den-migrate runs first
```

- **An update of the application is a Helm upgrade.** It does not render,
  preview or deploy any recipe. A database is not touched because the
  application's version changed.
- **A recipe change is a cloud-side change.** It goes through the cloud's
  preview and deployment, and its line says whether the database restarts,
  fails over or is replaced, from the override's `change`. The chart is not
  upgraded unless an output changed, and then only the Secret and the
  services that read it.
- **`helm rollback` returns the containers to the previous revision, not
  the data** ([Helm](https://helm.sh/docs/overview/)). That is why the next
  section exists.

## What a recipe owes an update

A release says what its update needs in `stack.yaml`: `update: {migration:
{service: den-migrate, …}, snapshot: [database], rollback: images}`. Two
things in that are the recipe's to supply.

**A snapshot before a migration.** For every need named under
`update.snapshot`, apply runs the recipe's `snapshot` operation after the
checks and before the migration service, waits for it to complete, and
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
| The MySQL container | `mysqldump --single-transaction` in a one-time job, to a second volume claim (design; the option is [documented](https://dev.mysql.com/doc/refman/8.4/en/mysqldump.html), its limits with schema changes were not read) | The same container, by loading the dump |
| `existing:` | None. Differently cannot snapshot what it did not create. | The update says so and asks for confirmation that a backup exists. |

**A restore procedure.** Rolling back data is never automatic. `rollback:
images` means a failed update returns the containers to the previous
version and leaves the database as the migration left it. If the data must
go back too, a person does it, and the recipe's `restore` text is what they
are given, with the snapshot's name filled in. On five of the six managed
products a restore creates a new instance, so the procedure is the same
three steps: restore the named snapshot into a new instance, check it, and
point the stack at it with `existing:` (or adopt it, open question 10).
Differently prints the cloud's command for the first step and runs none of
it.

## Open questions

1. **Compose has its own attribute for a service another program
   supplies.** Since Compose 2.36 a service can carry `provider:` with a
   `type` and `options`; Compose runs a plugin of that name and passes what
   it reports to dependent services
   ([services reference](https://docs.docker.com/reference/compose-file/services/),
   [provider protocol](https://github.com/docker/compose/blob/main/docs/extension.md)).
   This design does not use it: the vendor's Compose files stay free of
   anything of Differently's, and needs are declared in `stack.yaml`.
   `AGENTS.md` asks for a standard before an invention, so the choice should
   be made knowingly. The attribute would let `docker compose up` create the
   managed database too, at the price of a Differently plugin on every
   laptop and option names inside the vendor's files.
2. **Two words are taken.** In the [vocabulary](../vocabulary.md), *profile*
   is a sandbox's size and *provider* is the company whose product runs
   sandboxes. Here a profile is `evaluation`, `small` or `production`, and a
   provider is who supplies a need. The example writes *stack profile* where
   a sandbox profile is nearby; the vocabulary page should say so. Rule 2 asks for a qualifier (*stack
   profile*) or another word (Compose's own `profiles` means something else
   again).
3. **Who creates the application user.** The job described under MySQL is
   the only part of a database recipe that is not the provider's format. The
   alternative is handing the application the administrator, which is
   simpler and breaks on RDS's rotation unless rotation is turned off.
4. **Where a recipe's resources are rendered.** In the target's deployment
   (one CloudFormation stack, one Infrastructure Manager deployment) or in
   one per stack. One per stack makes deleting a stack clean and keeps a
   database's lifetime apart from the cluster's; it needs the target's
   network as inputs.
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
    new instance into the recipe's deployment (a CloudFormation import, a
    Terraform import block) keeps it and is more to build.
11. **Who makes the chart.** This page assumes a chart exists for the
    release's services and that it can leave a service out and read a
    Secret by name. Compose Bridge and Kompose can both produce a chart from
    Compose files; in both, that ability is in the source and not in the
    user guide.
12. **The Google Cloud Redis recipe waits on a provider release.** Either it
    ships when `google_memorystore_auth_token` does, or it starts on
    Memorystore for Redis, whose AUTH string the provider already returns,
    and moves later.

## What was not examined

- Nothing was created, previewed or validated in any cloud. No module was
  compiled, planned or applied, and no template was
  written, so no CloudFormation, Terraform or ARM property name here has
  been through a linter. Property names come from the providers' pages on
  2026-12-02.
- Marked unverified above: binary log retention for Cloud SQL for MySQL;
  a backup schedule and replica zones for Memorystore for Valkey; whether
  Google recommends Valkey for new work; whether Infrastructure Manager
  fetches registry modules, and whether the Google provider versions the
  modules need run on its Terraform 1.5.7; whether a compiled Bicep module
  is byte-for-byte repeatable; `mysqldump`'s limits during schema changes; whether ElastiCache Serverless works with a non-cluster client;
  the RDS `t4g` figures and maintenance window format (read from a summary);
  the Azure Managed Redis size names; SLA percentages for Azure; the end
  dates of MySQL 8.4 support upstream.
- Two provider pages contradict each other and the recipe takes the
  cautious reading: whether Cloud SQL storage can shrink, and whether a
  deleted Azure MySQL server's backups survive.
- Prices, quotas and which regions offer each size.
- Email, object storage and other needs; PostgreSQL; providers that are not
  a cloud's own (PlanetScale and the like); a Docker host as a target.
- Moving data: from a container to a managed database when a stack leaves
  `evaluation`, or between clouds. The design refuses and says so.
- Whether OpenWork's drivers work with MySQL 8.4's default authentication
  and with Valkey. Nothing was run against either.
- The local console pages as they are today were read for their structure
  (the install wizard's review card and planned resources list); no screen
  was built or tested with a person.
