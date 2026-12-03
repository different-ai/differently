# AWS readiness for the first real run (2026-12-02)

Question: when someone first runs Differently's application deployment on a
real AWS account (a cluster, a managed MySQL 8.4, a Redis-compatible cache,
then the application's Helm chart), what makes it fail? This page lists what
was found before any money was spent, and the checklist for that first run.

**A review, not a feature.** No released Differently deploys an application.
The designs reviewed are the
[chart contract](https://github.com/different-ai/differently/pull/249), the
[need recipes](https://github.com/different-ai/differently/pull/247) and the
[cloud standards review](https://github.com/different-ai/differently/pull/246),
and the code is what `differently cloud apply` renders for AWS today
(`cmd/differently/infra_aws.go`, `deploy/terraform/aws`) plus two unmerged
drafts: the Terraform engine with its MySQL recipe (`internal/needs`) and the
Helm deployment (`internal/chart`), both read from their authors' working
copies on 2026-12-02. They will have moved since; each finding names what it
was found in.

Each finding is marked:

- **Run**: a minimal configuration was written and passed, or failed,
  `init -backend=false` and `validate` on both OpenTofu 1.13.11 and
  Terraform 1.17.3, each in its own folder, with `hashicorp/aws` 6.74.0; or
  the fact was read from the module source that `init` downloaded or from
  the provider's schema.
- **Docs**: read on 2026-12-02 on the page linked beside it.
- **Unconfirmed**: neither. It is here because it is cheap to rule out and
  expensive to meet.

Nothing was created, planned or applied, and no AWS account was used:
`validate` checks names and types, not what AWS accepts. No linter
(`tflint`, `trivy`, `checkov`) was installed. The two tools agreed on every
configuration; where they differ is the lock file
([12](#12-one-lock-file-does-not-serve-both-tools)).

## The short list

Six things would stop the first run or break it within a week. The first
four are certain; the last two depend on the application's own client.

1. The cluster has no storage driver, so a volume claim never binds
   ([1](#1-a-volume-claim-never-binds)).
2. The cluster has no ingress controller, so the application gets no address
   ([2](#2-an-ingress-gets-no-address)).
3. The database's security group description has an apostrophe, which EC2
   refuses ([3](#3-the-security-groups-description-is-refused)).
4. The application is handed a password RDS replaces every seven days
   ([4](#4-the-applications-database-password-changes-after-seven-days)).
5. The database requires TLS and the connection URL does not ask for it
   ([5](#5-the-database-requires-tls-and-the-url-does-not-ask-for-it)).
6. The database admits one security group, and which one the nodes carry
   depends on how the cluster was made
   ([6](#6-the-database-admits-a-security-group-the-nodes-may-not-carry)).

## Findings that fail the first run

### 1. A volume claim never binds

**Docs.** A cluster created outside the console gets the VPC CNI, CoreDNS
and `kube-proxy` and nothing for storage: "you must install the Amazon EBS
CSI to your cluster before deploying the workloads"
([create a cluster](https://docs.aws.amazon.com/eks/latest/userguide/create-cluster.html),
[EBS CSI driver](https://docs.aws.amazon.com/eks/latest/userguide/ebs-csi.html)).
`renderCFN` adds two add-ons, `vpc-cni` and `eks-pod-identity-agent`;
`deploy/terraform/aws` adds `coredns` and `kube-proxy`. Neither adds
`aws-ebs-csi-driver`.

What breaks: every volume claim. That is the bundled database of the
`evaluation` profile (the example chart's MySQL StatefulSet, and the one
`internal/chart/incluster.go` writes), and Differently's own chart where it
keeps data on a volume. The pod stays `Pending`, and `helm upgrade --wait`
ends in a timeout that names no cause.

**Unconfirmed**, and part of the same failure: that a new EKS cluster has no
default StorageClass. It is widely reported for Kubernetes 1.30 and later
and is not on a current AWS page. For EKS Auto Mode AWS does say it: "EKS
Auto Mode does not create a StorageClass for you"
([create a storage class](https://docs.aws.amazon.com/eks/latest/userguide/create-storage-class.html)).
A claim with no `storageClassName`, which is what both charts write, needs a
default class.

The fix is on the cluster: the `aws-ebs-csi-driver` add-on with a role
through EKS Pod Identity (policy `AmazonEBSCSIDriverPolicyV2` in today's
page, service account `ebs-csi-controller-sa` in `kube-system`), and one
`gp3` StorageClass with provisioner `ebs.csi.aws.com` marked as the default.
The add-on with its role passes `validate` in the
[cluster sketch](#what-a-terraform-cluster-must-get-right) (**Run**). The
deploy side should check `kubectl get storageclass` for a default before it
applies anything with a volume claim, and refuse with that sentence.

### 2. An Ingress gets no address

**Docs.** The AWS Load Balancer Controller is a prerequisite for a load
balancer from an Ingress
([application load balancing](https://docs.aws.amazon.com/eks/latest/userguide/alb-ingress.html)).
Without it only a Service of type `LoadBalancer` gets anything: "The legacy
cloud provider creates Classic Load Balancers", and AWS says to "install the
AWS Load Balancer Controller and avoid using the legacy cloud provider"
([the controller](https://docs.aws.amazon.com/eks/latest/userguide/aws-load-balancer-controller.html)).
That an Ingress with no controller is served by nothing is how Kubernetes
works; the AWS page does not say it in a sentence.

Neither cluster definition installs a controller. The example chart and
OpenWork's description turn the Ingress on with a host, and nothing else.
On EKS an address needs all of:

- the controller, with an IAM role through Pod Identity for the service
  account `aws-load-balancer-controller` in `kube-system`;
- an IngressClass `alb`, named by the Ingress;
- on the Ingress, `alb.ingress.kubernetes.io/scheme: internet-facing`,
  `alb.ingress.kubernetes.io/target-type: ip`, a certificate from AWS
  Certificate Manager in `alb.ingress.kubernetes.io/certificate-arn` and
  `alb.ingress.kubernetes.io/listen-ports: '[{"HTTPS":443}]'`, as
  [the AWS guide](../deploy/aws.md) shows for Differently's own chart;
- subnets tagged `kubernetes.io/role/elb=1` (public) and
  `kubernetes.io/role/internal-elb=1` (private), which both cluster
  definitions already set; the controller finds subnets by these tags and
  does not look at route tables;
- a DNS record from the address to the load balancer's name.

The description file has no word for the class or the annotations, so today
they can only come from the customer's own values files. They belong to the
cluster, not to the application, which argues for a setting on the target
that every stack there receives. Until that is decided, `differently diff`
should at least refuse a stack with addresses on a cluster where
`kubectl get ingressclass` returns nothing.

### 3. The security group's description is refused

**Docs** for the rule; `validate` cannot see it (**Run**: the configuration
passes). The MySQL recipe draft writes
`description = "MySQL for <stack>, from the cluster's nodes only"`. A
security group description allows `a-z`, `A-Z`, `0-9`, spaces and
`._-:/()#,@[]+=&;{}!$*`
([CreateSecurityGroup](https://docs.aws.amazon.com/AWSEC2/latest/APIReference/API_CreateSecurityGroup.html)).
An apostrophe is not in the set, so the first apply fails on its first
resource. Fix: "from the cluster nodes only". Worth a test over every
recipe's rendered strings, since the next description will be written the
same way.

### 4. The application's database password changes after seven days

**Docs** and **Run**. The recipe draft has RDS keep the administrator's
password in Secrets Manager and returns that administrator, `differently`,
as the application's user, with the password as a reference to the secret.
RDS "rotates the secret every seven days by default"
([RDS and Secrets Manager](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/rds-secrets-manager.html)).
The Kubernetes Secret is written at apply, so a week later it holds a
password that no longer works, and every new connection fails. The recipes
design avoids this with a one-time job that creates an application user; the
draft does not have the job.

The module says rotation cannot be turned off when the instance is created
(`terraform-aws-modules/rds` 7.2.2, `modules/db_instance/main.tf`). Two
smaller fixes pass `validate`:

- **A password Differently generates.** `manage_master_user_password =
  false`, `password_wo` from a variable declared `ephemeral`, and
  `password_wo_version`. State never holds it, Differently keeps it where it
  keeps the Secret's other generated values, and nothing rotates behind the
  application's back. An ephemeral variable must be given again when a saved
  plan is applied.
- **A slower rotation.** `manage_master_user_password_rotation = true` with
  `master_user_password_rotation_automatically_after_days = 365`, and the
  Secret written again on every apply. It still breaks once a year without
  one.

Either way the Secret writer should treat a need's password as something
that can differ between applies, and restart what reads it when it does.

Kept as it is, the managed password has a second problem (**Unconfirmed**):
RDS generates it from every printable character except `/`, `@`, `"` and
space, so a URL built by pasting it in can contain `#`, `?` or `%`. User and
password must be percent-encoded when the URL is built.

### 5. The database requires TLS and the URL does not ask for it

**Docs** for the server's side, **Unconfirmed** for the application's. The
recipe sets `require_secure_transport = 1`, which is right, takes effect
without a reboot and is off by default on 8.4
([requiring TLS](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/mysql-ssl-connections.require-ssl.html)).
RDS then refuses any connection that is not TLS. The application receives
`mysql://user:password@host:3306/database`, and common drivers do not use
TLS for that unless told to. The need's `tls` and `caCertificate` are
separate fields that a chart reading only the URL never sees.

The bundled MySQL accepts plaintext, so a chart can work on `evaluation` and
fail its migration on `small`. Nobody has read OpenWork's client for this,
or for MySQL 8.4's `caching_sha2_password`; both are one look at its driver
and settings, and should happen before the database is created. The chart
contract should say that a database need's `tls` must reach the pod.

The cache has the same shape: the managed one is TLS-only with a named user,
so its URL is `rediss://USER:PASSWORD@host:6379`, where the bundled one is
`redis://host:6379`.

### 6. The database admits a security group the nodes may not carry

**Docs** and **Run**. The recipe admits port 3306 from one security group,
"the cluster nodes' security group". Which group that is depends on how the
cluster was made:

| Cluster made by | Nodes carry | `aws eks describe-cluster … clusterSecurityGroupId` |
| --- | --- | --- |
| Today's CloudFormation template: a managed node group with no launch template | The EKS cluster security group, which EKS puts on "Network interfaces of the nodes in any managed node group" ([security group requirements](https://docs.aws.amazon.com/eks/latest/userguide/sec-group-reqs.html)) | The right group |
| `terraform-aws-modules/eks` 21, which `deploy/terraform/aws` uses | The module's own node security group. `attach_cluster_primary_security_group` defaults to false, so the cluster security group is not on the nodes (read in 21.30.2). | The wrong group: nothing can reach the database |
| EKS Auto Mode | Set by the NodeClass; which group the built-in one uses was not found | Unconfirmed |

With the wrong group the database is created and billed, and the migration
hook times out on 3306. The recipe should take a list and write one rule per
group, and whoever reads the cluster should pass the cluster security group
together with the groups found on the node group's instances.

The same reader must not take private subnets from `describe-cluster`: on
today's template its `subnetIds` are the two private and the two public
subnets. Choose by the tag `kubernetes.io/role/internal-elb=1`.

## Findings that fail later, or by chance

### 7. The backup window can collide with the maintenance window

**Docs** for the rule, **Unconfirmed** for the chance. The recipe sets the
maintenance window (Sunday 03:00 to 04:00 UTC) and no backup window. RDS
then picks 30 minutes at random from an eight-hour block per Region, which
for `us-east-1` is 03:00 to 11:00 UTC, and "the backup window can't overlap
with the weekly maintenance window"
([backups](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_ManagingAutomatedBackups.html)).
Whether RDS steers its choice away from the window it was given is not
documented. Set `backup_window`, for example the hour before the maintenance
window, and the question goes away.

### 8. A change of size waits until Sunday

**Docs.** The module's `apply_immediately` defaults to false. A change of
instance class, of Multi-AZ or of allocated storage then waits for the
maintenance window; deletion protection, the storage ceiling and a change of
backup retention between two nonzero values apply at once
([settings for DB instances](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/USER_ModifyInstance.Settings.html)).
The recipe's effects call these "restarts" and "online", and the next plan
would show the same change again until the window passes. Set
`apply_immediately = true`, or say "at the next maintenance window".

### 9. A restore lands outside the cluster's network

**Unconfirmed** today (from the `RestoreDBInstanceFromDBSnapshot`
reference, not read again). The recipe's restore text gives
`aws rds restore-db-instance-from-db-snapshot` with the snapshot and a new
name. With nothing else the new instance goes into the account's default
subnet group and security group with the default parameter group: not in the
cluster's network, or an error where there is no default VPC, and without
`require_secure_transport`. The text needs `--db-subnet-group-name`,
`--vpc-security-group-ids`, `--db-parameter-group-name` and
`--no-publicly-accessible`, filled in.

The snapshot itself: `aws rds create-db-snapshot` wants the instance
`available`, and straight after an apply that changed it, it can be
`modifying`. Run `aws rds wait db-instance-available` first.

### 10. Names longer than 40 characters

**Docs.** The engine cuts a need's name at 60 characters. RDS allows 63. An
ElastiCache replication group, user and user group allow 40, with no two
hyphens together
([CreateReplicationGroup](https://docs.aws.amazon.com/AmazonElastiCache/latest/APIReference/API_CreateReplicationGroup.html)).
The cache recipe needs its own limit.

### 11. The default cluster uses four of a new account's five vCPUs

**Docs.** The default quota for On-Demand Standard instances is 5 vCPUs
([EC2 quotas](https://docs.aws.amazon.com/ec2/latest/instancetypes/ec2-instance-quotas.html)).
Two `m6i.large`, the default, are 4. There is no room for a third node, nor
for the extra node a managed node group starts while it updates. `size:
standard` (two `m6i.xlarge`, 8 vCPUs) does not fit at all: the node group
fails after the control plane has been created and billed. Nothing checks
the quota before a deploy.

### 12. One lock file does not serve both tools

**Run.** This settles open question 11 of the recipes design. Each tool
writes `.terraform.lock.hcl` for its own registry:
`registry.opentofu.org/hashicorp/aws` from OpenTofu,
`registry.terraform.io/hashicorp/aws` from Terraform, with different
checksums for the same version 6.74.0.

| Given the other tool's lock file | `init` | `init -lockfile=readonly` |
| --- | --- | --- |
| Terraform 1.17.3, OpenTofu's file | Succeeds and writes its own entries in place of OpenTofu's | Fails: "Provider dependency changes detected" |
| OpenTofu 1.13.11, Terraform's file | Succeeds and rewrites the entries to its registry: "The version selections were preserved, but the hashes were not because the OpenTofu project's provider releases are not byte-for-byte identical" | Fails the same way |

So a generated lock file pins providers for one tool only. If the engine
ships one, it needs one per tool, chosen by the tool that owns the target's
state; with `-lockfile=readonly` the wrong one stops `init`, and without it
the pin is silently replaced. The recipe draft ships none today, so `init`
takes the newest provider its constraint allows each time.

Nothing else differed. All six configurations are valid on both tools with
the same module and provider versions, the wrong `passwords_wo` placement
fails on both with the same message, and `tofu fmt` and `terraform fmt`
give the same output for the generated file.

## Findings for the cache recipe, before it is written

**Run**, against the provider's schema and `terraform-aws-modules/elasticache`
1.11.2. A configuration with all of this passes `validate`.

- `passwords_wo` on `aws_elasticache_user` is one string at the top of the
  resource, with `passwords_wo_version`. It is not a list and not inside
  `authentication_mode`; written there, `validate` fails with "An argument
  named "passwords_wo" is not expected here". The recipes design names the
  argument and not its place.
- The module's `user-group` submodule passes only `passwords`, which state
  stores. The user and the user group have to be the recipe's own two
  resources.
- The module's `engine` defaults to `redis`. Set `valkey`.
- `transit_encryption_mode`: the RBAC page says it "must be `required` or
  omitted" at creation; the API reference describes reaching `required` in
  two steps. **Docs disagree.** Omitting it with `transit_encryption_enabled
  = true` is the form both allow
  ([RBAC](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/Clusters.RBAC.html)).

**Docs.**

- Valkey on ElastiCache is 7.2, 8.0 to 8.2, and 9.0 to 9.1, with parameter
  group families `valkey7`, `valkey8` and `valkey9`
  ([versions](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/engine-versions.html)).
- A Valkey user group needs no `default` user; the built-in one is switched
  off when the group is attached. A user group with engine `valkey` attaches
  only to Valkey.
- A password is 16 to 128 printable characters without `,`, `"`, `/`, `@`.
- `cache.t4g.small` is a current Valkey node type; Multi-AZ needs one
  replica in another zone and names no node type it excludes.

## Checked and found right

| | How |
| --- | --- |
| The MySQL recipe as rendered for `production`: every module input name and type, the parameter group family `mysql8.4`, `db_instance_master_user_secret_arn` | **Run** |
| Provider pins agree: `rds` 7.2.2 asks for `aws` 6.28 or later, `elasticache` 1.11.2 for 5.93, `eks` 21.30.2 for 6.59, `eks-pod-identity` 2.12.0 for 6.28. One configuration can hold all four on 6.74.0. `rds` needs OpenTofu or Terraform 1.11.1, which is the engine's floor. | **Run** |
| `deploy/terraform/aws`, whose header says it was never validated, with `eks` 21.30.2 and `vpc` 6.9.0 | **Run**: valid. It lacks the EBS CSI add-on and NetworkPolicy in the VPC CNI. |
| `engine_version = "8.4"`: RDS takes a major version and picks a recent minor ([versions](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/MySQL.Concepts.VersionMgmt.html)) | **Docs** |
| `db.t4g.medium`, `db.m7g.large`, `db.m7g.xlarge` with MySQL 8.4 ([instance classes](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/Concepts.DBInstanceClass.Support.html)). Not every Region or zone: see the checklist. | **Docs** |
| The state backend: `use_lockfile = true`, `encrypt`, a bucket with versioning and public access blocked, created with the `aws` CLI before `init`; `LocationConstraint` left out for `us-east-1` | **Docs** for the settings; the commands were read, not run |
| Refusing a state the other tool wrote. Neither tool documents that OpenTofu 1.13 and Terraform 1.17 can share a state. | **Docs**: nothing found either way, so refusing is right |
| The CloudFormation template: `AL2023_x86_64_STANDARD` is current and Amazon Linux 2 ended with Kubernetes 1.32; `{"enableNetworkPolicy":"true"}` is still how the VPC CNI is told to enforce NetworkPolicy; the Pod Identity trust policy has `sts:AssumeRole` and `sts:TagSession`; `API_AND_CONFIG_MAP` allows access entries | **Docs** |

Small things in the recipe draft: the module names the final snapshot
`<prefix>-<identifier>-<random>`, so a prefix that already holds the
identifier doubles it (pass `final`); the subnet group and parameter group
get a generated suffix, so the names `diff` lists for them are prefixes; the
generated `main.tf` is not in `tofu fmt` form.

## What a Terraform cluster must get right

If clusters move from CloudFormation to Terraform, this is the list, each
item checked in a sketch that passes `validate` (**Run**) with
`terraform-aws-modules` `eks` 21.30.2, `vpc` 6.9.0 and `eks-pod-identity`
2.12.0.

| | Must | Why |
| --- | --- | --- |
| Version | Name a Kubernetes version in standard support. Today: 1.34 (ends 2 December 2026), 1.35 (27 March 2027), 1.36 (2 August 2027), 1.37 (1 December 2027) ([versions](https://docs.aws.amazon.com/eks/latest/userguide/kubernetes-versions.html)). | Extended support costs more per hour. `deploy/terraform/aws` defaults to 1.35; the CloudFormation template names none and takes AWS's default, which "might not be the latest". |
| Add-ons | `vpc-cni` with `enableNetworkPolicy` and `eks-pod-identity-agent`, both before the nodes; `coredns`; `kube-proxy`; `aws-ebs-csi-driver` with its Pod Identity role. | Findings 1 and the sandbox egress rules. `deploy/terraform/aws` leaves NetworkPolicy out. |
| A default StorageClass | One `gp3` class, default. It is a Kubernetes object, so Helm or `kubectl` applies it after the cluster exists, not the AWS provider. | Finding 1. |
| Ingress | The load balancer controller's IAM role in Terraform; the controller itself and its IngressClass with Helm afterwards. | Finding 2. |
| Node groups | `AL2023_x86_64_STANDARD`; instance types the Region's zones offer; the node group on private subnets. | |
| Access | `enable_cluster_creator_admin_permissions = true`, and `endpoint_public_access = true`: the module's default is a private endpoint, which a laptop cannot reach. A pipeline's role needs its own access entry (`aws eks create-access-entry`, then `associate-access-policy` with `AmazonEKSClusterAdminPolicy`): the creator's does not cover it ([access entries](https://docs.aws.amazon.com/eks/latest/userguide/creating-access-entries.html)). | A cluster created on a laptop is otherwise closed to the pipeline, and the reverse. |
| Identity for pods | EKS Pod Identity: the agent add-on and roles trusted by `pods.eks.amazonaws.com`. It works on Linux EC2 nodes only, not Fargate ([Pod Identity](https://docs.aws.amazon.com/eks/latest/userguide/pod-identities.html)). `enable_irsa = false` unless something needs the OIDC provider. | One mechanism. The CloudFormation template creates an OIDC provider nothing uses. |
| Network outputs | The VPC, the private subnets, and both security groups (node and cluster). | Finding 6: a recipe joins the cluster through these. |
| What the module adds unasked | A KMS key for Kubernetes secrets and a CloudWatch log group for control-plane logs. | Both are billed, both need permissions the CloudFormation path does not, and a KMS key takes at least seven days to delete. |
| One provider version | `aws` 6.59 or later, which also satisfies every recipe module. | A cluster and its needs can share a provider cache, though they keep separate states. |

EKS Auto Mode would remove the node groups, the storage driver and the load
balancer controller from this list; a StorageClass and an IngressClass still
have to be created by hand there
([Auto Mode load balancing](https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html)).
Whether Differently's sandboxes run on Auto Mode nodes was not looked at.

## How a pod reaches the database

Inside the VPC, with nothing in between. With the VPC CNI a pod has an
address in the node's subnet and the node's security groups, so a rule that
admits the node's group admits the pod. The RDS endpoint's name resolves to
a private address from inside the VPC. No endpoint service, peering or
public address is involved, and `publicly_accessible = false` keeps the name
private. Two things can still be in the way: a security group the nodes do
not carry (finding 6), and a NetworkPolicy in the application's namespace
that denies egress, which would need to allow the VPC's range on 3306 and
6379. Per-pod security groups are a separate EKS feature that excludes `t`
instance types and is not needed here.

## Pre-flight checklist for the first real run

In order. Stop at the first line that fails.

### The account

- [ ] **A paid plan.** An account opened since July 2025 may be on the free
  plan, which gives "access to select AWS services and features" and closes
  when its credits or six months run out
  ([free plan](https://docs.aws.amazon.com/awsaccountbilling/latest/aboutv2/free-tier-plans.html)).
  Whether it allows EKS, a NAT gateway or a Multi-AZ database was not found.
  Upgrade first: Console, "Upgrade plan".
- [ ] **A Region and two zones that offer every size.** For the Region:

  ```bash
  aws ec2 describe-instance-type-offerings --location-type availability-zone \
    --filters Name=instance-type,Values=m6i.large --query 'InstanceTypeOfferings[].Location'
  ```

  ```bash
  aws rds describe-orderable-db-instance-options --engine mysql --engine-version 8.4 \
    --db-instance-class db.m7g.large --query 'OrderableDBInstanceOptions[].AvailabilityZones[].Name'
  ```

  Repeat the second for `db.t4g.medium`. The cluster's subnets are in the
  Region's first two zones, and the database must be offered in both.
- [ ] **Quotas.** vCPUs for the nodes (default 5; two `m6i.large` use 4),
  Elastic IPs (default 5, the NAT gateway takes one), VPCs (default 5):

  ```bash
  aws service-quotas get-service-quota --service-code ec2 --quota-code L-1216C47A
  ```

  The quota code is from memory and was not checked against an account; the
  console's Service Quotas page shows the same number under "Running
  On-Demand Standard instances". RDS (40 instances) and ElastiCache (300
  nodes) are not a concern.
- [ ] **A domain and a certificate.** A certificate in AWS Certificate
  Manager, in the cluster's Region, for the application's addresses, and
  the right to add DNS records for them.

### The machine

- [ ] `aws` (version 2), `kubectl`, `helm`, and `tofu` 1.11.1 or later (or
  `terraform`, but then every later run on this target must also use
  Terraform).
- [ ] **Signed in to the target's account**, and the profile named on the
  target:

  ```bash
  aws sts get-caller-identity --profile PROFILE
  ```

### Permissions

For a first run on an account made for it, `AdministratorAccess` is the
honest answer: the cluster alone creates IAM roles, a VPC, a NAT gateway and
node groups. A narrower role needs at least:

| For | Actions |
| --- | --- |
| The cluster | CloudFormation on the stack; `eks:*` on the cluster; EC2 for the VPC, subnets, routes, NAT gateway, Elastic IP and security groups; `iam:CreateRole`, `iam:AttachRolePolicy`, `iam:PassRole`, `iam:CreateOpenIDConnectProvider`; `iam:CreateServiceLinkedRole` for `eks.amazonaws.com` and `eks-nodegroup.amazonaws.com` ([EKS policy examples](https://docs.aws.amazon.com/eks/latest/userguide/security-iam-id-based-policy-examples.html)). AWS publishes no complete list for a cluster with its network; this one was not tested. |
| The state bucket | Once: `s3:CreateBucket`, `s3:PutBucketVersioning`, `s3:PutBucketPublicAccessBlock`, `s3:PutBucketTagging`. Every run: `s3:ListBucket` on the bucket; `s3:GetObject`, `s3:PutObject` and `s3:DeleteObject` on `stacks/*` (the state and its `.tflock` object) ([S3 backend](https://developer.hashicorp.com/terraform/language/backend/s3), [OpenTofu](https://opentofu.org/docs/language/settings/backends/s3/)). |
| The database | `rds:*` on the instance, subnet group, parameter group and snapshots; EC2 security group actions; `iam:CreateServiceLinkedRole` for `rds.amazonaws.com`, which RDS uses on the account's first instance ([service-linked roles](https://docs.aws.amazon.com/AmazonRDS/latest/UserGuide/UsingWithRDS.IAM.ServiceLinkedRoles.html)); `secretsmanager:GetSecretValue` and `DescribeSecret` on `rds!db-*` while RDS keeps the password. |
| The cache | `elasticache:*` on the replication group, subnet group, parameter group, user and user group; `iam:CreateServiceLinkedRole` and `iam:PutRolePolicy` for `elasticache.amazonaws.com` ([service-linked roles](https://docs.aws.amazon.com/AmazonElastiCache/latest/dg/using-service-linked-roles.html)). |
| The cluster's API | An access entry with a Kubernetes policy. The creator has one; anyone else needs one made for them. |

**A GitHub Actions role**, in addition:

- [ ] The account has an IAM identity provider for
  `https://token.actions.githubusercontent.com` with audience
  `sts.amazonaws.com`. A new account has none
  ([configure-aws-credentials](https://github.com/aws-actions/configure-aws-credentials), v6).
- [ ] The role's trust policy matches the repository's `sub` claim. A
  repository created since 15 July 2026 has the new form,
  `repo:ORG@ORG_ID/REPO@REPO_ID:ref:refs/heads/BRANCH`; older ones keep
  `repo:ORG/REPO:ref:refs/heads/BRANCH` unless opted in. The wrong form
  fails with "Not authorized to perform sts:AssumeRoleWithWebIdentity".
- [ ] The role has an access entry on the cluster.
- [ ] The workflow installs the same tool, `tofu` or `terraform`, that
  wrote the target's state.

### The cluster, after `differently cloud apply`

Until the cluster definition does these itself (findings 1 and 2):

- [ ] The EBS CSI driver add-on is installed with its role, and
  `kubectl get storageclass` shows a default.
- [ ] The AWS Load Balancer Controller is installed with its role, and
  `kubectl get ingressclass` shows `alb`.
- [ ] The values file for the stack carries the Ingress class and the four
  annotations from finding 2.

### The application

- [ ] Its MySQL client turns TLS on for the URL it is given, and can use
  `caching_sha2_password` (finding 5).
- [ ] Its Redis client accepts `rediss://` with a user name.

### The fixes that must be in the build

- [ ] Findings 3, 4 and 6 are fixed in the build being run. Each is a
  failure that only shows after something billed has been created.

### Expected cost

**Docs**: on-demand list prices for `us-east-1` from the AWS Price List
files on 2026-12-02, in US dollars per hour.

| | `small` | `production` |
| --- | --- | --- |
| EKS control plane, standard support | 0.10 | 0.10 |
| Two `m6i.large` nodes at 0.096 | 0.192 | 0.192 |
| NAT gateway | 0.045 | 0.045 |
| Public IPv4 addresses at 0.005: one for the NAT gateway, two for the load balancer | 0.015 | 0.015 |
| Application Load Balancer | 0.0225 | 0.0225 |
| RDS for MySQL: `db.t4g.medium` in one zone; `db.m7g.large` Multi-AZ | 0.065 | 0.337 |
| ElastiCache for Valkey, `cache.t4g.small` at 0.0256: one node; two | 0.0256 | 0.0512 |
| **Per hour** | **0.47** | **0.76** |
| **Per day** | **about 11** | **about 18** |
| **Per month (730 hours)** | **about 340** | **about 560** |

On top, per month: database storage (20 GiB at 0.115, or 50 GiB Multi-AZ at
0.23, so 2.30 or 11.50), node disks (0.08 per GiB), 0.40 for the secret RDS
keeps, and what is used: 0.045 per GB through the NAT gateway, load balancer
capacity units at 0.008, backup storage beyond the free allowance at 0.095
per GB. A Terraform cluster from the `eks` module adds a KMS key (1.00) and
control-plane logs (0.50 per GB). The cluster alone, with no stack, is 0.34
an hour, about 8 a day.

A cluster on a Kubernetes version in extended support is 0.50 an hour for
the control plane where standard support is 0.10.

A first run that is taken down the same day costs about 20 dollars. What
makes it cost more is what stays: a database with deletion protection, its
final snapshot, the NAT gateway and the load balancer all bill until
removed.

## Taking it down

In this order, or something is left behind and billed:

1. Remove the stack's Helm release. That deletes the Ingress, and the
   controller then deletes the load balancer. A load balancer left behind
   holds network interfaces in the subnets and the VPC cannot be deleted.
2. Turn deletion protection off (`deletionProtection: false`, apply), then
   remove the needs. Outside `evaluation` a final snapshot is kept: delete
   it by hand when it is no longer wanted.
3. Delete volume claims, so their EBS volumes go.
4. Remove the cluster (delete its CloudFormation stack).
5. Empty and delete the state bucket last. It is versioned, so every
   version of every object has to go before the bucket can.

RDS's managed secret is deleted with the instance. A KMS key, if the
Terraform cluster module created one, stays for at least seven days.

## What was not checked

- Nothing ran in an AWS account. No plan, no apply, no CloudFormation
  change set, no `aws` command: the `aws` CLI is not installed on the
  machine used. Every "fails at apply" above is from documentation.
- Both tools ran `init` and `validate` only. Whether a state written by
  one can be read by the other was not tried: it needs a backend and an
  apply.
- The CloudFormation template was read, not validated: `aws cloudformation
  validate-template` needs credentials. No template linter was installed.
- OpenWork's chart and its database and cache clients were not read.
- The two drafts were read from working copies that had not been committed.
  The Helm deployment had no code yet that reads the cluster's network or
  writes a need's Secret, so findings 4 to 6 on that side are about what it
  will have to do.
- The Redis recipe did not exist; the cache findings are from a sketch of
  it.
- The IAM action lists were assembled from separate pages and were not
  tested with a restricted role.
- Marked unconfirmed above: the default StorageClass on a new cluster; the
  free plan's limits; whether RDS avoids a maintenance window when it picks
  a backup window; the characters in an RDS-generated password; the restore
  command's defaults; which security group EKS Auto Mode's built-in
  NodeClass uses; whether `transit_encryption_mode = "required"` is accepted
  when a replication group is created.
- Prices are list prices for one Region on one day; data transfer, load
  balancer capacity units and snapshot storage depend on use.
- AWS only. Google Cloud and Azure have their own pages to write.
